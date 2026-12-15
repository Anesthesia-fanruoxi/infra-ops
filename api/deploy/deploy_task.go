// 部署执行引擎与任务查询：批量 SSH 执行、进度事件推送。
package deploy

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	icrypto "infra-ops/common/crypto"
	"infra-ops/common/eventbus"
	"infra-ops/common/resp"
	"infra-ops/common/sshx"
	"infra-ops/model"
	"infra-ops/store/repo"
	"infra-ops/store/setting"
)

const (
	execTimeout = 600 * time.Second // 单台执行超时（安装类脚本耗时较长）
	// 单台输出上限 1MB：漏洞扫描的输出量最大（公告列表近 60KB + CVE 引用映射，
	// 大量公告的主机还会更高）——原 64KB 会静默截断（截断处现追加提示，见 limitedBuffer）。
	outputLimit = 1 << 20
)

// deployHandler 部署执行与任务查询。
type deployHandler struct {
	tplRepo   *repo.DeployRepo
	hostRepo  *repo.HostRepo
	credRepo  *repo.CredentialRepo
	mysqlRepo *repo.MySQLRepo       // 渲染前展开「选择的平台 MySQL 连接」用（地址 / 管理员凭据）
	settings  *setting.SettingsRepo // 平台设置：MySQL 客户端镜像等
	cryptoS   *icrypto.Service
	sshC      *sshx.Client
	bus       *eventbus.Bus
	conc      int // 执行并发数；<=0 表示按主机数自适应
}

func NewDeployHandler(tplRepo *repo.DeployRepo, hostRepo *repo.HostRepo,
	credRepo *repo.CredentialRepo, mysqlRepo *repo.MySQLRepo,
	settingsRepo *setting.SettingsRepo, cryptoS *icrypto.Service, sshC *sshx.Client,
	bus *eventbus.Bus, concurrency int) *deployHandler {
	return &deployHandler{tplRepo: tplRepo, hostRepo: hostRepo, credRepo: credRepo,
		mysqlRepo: mysqlRepo, settings: settingsRepo,
		cryptoS: cryptoS, sshC: sshC, bus: bus, conc: concurrency}
}

type runReq struct {
	TemplateID  int64                       `json:"template_id" binding:"required"`
	HostIDs     []int64                     `json:"host_ids" binding:"required,min=1"`
	Params      map[string]string           `json:"params"`       // 任务级默认变量
	HostParams  map[int64]map[string]string `json:"host_params"`  // 主机级变量覆盖 host_id -> {k:v}
	Configs     map[string]string           `json:"configs"`      // 任务级自定义配置 config_key -> 内容（非空则覆盖默认配置文件）
	HostConfigs map[int64]map[string]string `json:"host_configs"` // 主机级自定义配置覆盖 host_id -> {key: content}
}

// deployProgress SSE 推送的进度事件。
type deployProgress struct {
	TaskID     int64  `json:"task_id"`
	HostID     int64  `json:"host_id"`
	Status     string `json:"status"`
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
	SuccessCnt int    `json:"success_cnt"`
	FailCnt    int    `json:"fail_cnt"`
	Total      int    `json:"total"`
	TaskStatus string `json:"task_status"` // running 或任务终态
}

// deployLogEvent 日志行事件（TopicDeployLogs，先落库再发布）。
type deployLogEvent struct {
	TaskID int64  `json:"task_id"`
	HostID int64  `json:"host_id"`
	HostIP string `json:"host_ip"`
	Text   string `json:"text"`
	ID     int64  `json:"id"`
	Ts     string `json:"ts,omitempty"`
}

// Run POST /api/deploy/run：创建任务并异步批量执行。
func (h *deployHandler) Run(c *gin.Context) {
	var req runReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误")
		return
	}
	tpl, err := h.tplRepo.GetTemplate(req.TemplateID)
	if err != nil || tpl == nil {
		resp.Fail(c, resp.CodeNotFound, "模板不存在")
		return
	}
	taskID, err := h.createAndRun(tpl, req.HostIDs, req.Params, req.HostParams, req.Configs, req.HostConfigs)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	resp.OK(c, gin.H{"task_id": taskID})
}

// createAndRun 校验渲染脚本、落库建任务并异步执行。
// 主机列表允许为空：任务照常创建并落执行记录（total=0）。
// hostParams 为逐主机变量覆盖（host_id -> {k:v}），为空则所有主机共用 params。
// configs/hostConfigs 为任务级/主机级自定义配置覆盖（config_key -> 内容），非空内容会在渲染期覆盖默认配置文件。
// 镜像由目标机自行拉取：平台不做镜像中转/预热，拉不到就是目标机的网络或登录态问题（由使用者自行配置）。
func (h *deployHandler) createAndRun(tpl *model.DeployTemplate, hostIDs []int64,
	params map[string]string, hostParams map[int64]map[string]string,
	taskConfigs map[string]string, hostConfigs map[int64]map[string]string) (int64, error) {
	ids := DedupInt64(hostIDs)

	var hosts []model.DeployTaskHost
	for _, id := range ids {
		hh, err := h.hostRepo.GetByID(id)
		if err != nil || hh == nil {
			continue // 台账中已删除的主机自动跳过（容错）
		}
		// 合并变量（模板默认 < 任务默认 < 主机覆盖）并做渲染校验，提前暴露缺参
		merged, err := mergeParams(tpl.Variables, params, hostParams[id])
		if err != nil {
			return 0, err
		}
		// 平台设置：MySQL 客户端镜像（脚本用它临时拉起容器执行建库/导表/建账号）。
		// 优先级：主机覆盖 > 任务参数 > 平台设置 > 模板默认——只在用户没显式指定时覆盖默认值。
		if !hasParam(params, "client_image") && !hasParam(hostParams[id], "client_image") {
			if v := h.mysqlClientImage(); v != "" {
				merged["client_image"] = v
			}
		}
		// 合并自定义配置（任务级 < 主机覆盖），以保留键 __cfg.<key> 并入 ParamsJSON 持久化
		cfgMerged, err := mergeConfigs(tpl.Configs, taskConfigs, hostConfigs[id])
		if err != nil {
			return 0, fmt.Errorf("主机 %s 自定义配置校验失败: %w", hh.Name, err)
		}
		for k, v := range cfgMerged {
			merged[cfgParamPrefix+k] = v
		}
		// 平台 MySQL 连接先展开再校验：否则「只选了连接、没填地址」会被误判成缺参
		checkParams, perr := shared.ApplyMySQLConn(merged, h.mysqlRepo, h.cryptoS)
		if perr != nil {
			return 0, fmt.Errorf("主机 %s 参数不可用: %w", hh.Name, perr)
		}
		if _, err := RenderScript(tpl.Script, tpl.Variables, checkParams); err != nil {
			return 0, fmt.Errorf("主机 %s 变量校验失败: %w", hh.Name, err)
		}
		pb, _ := json.Marshal(merged)
		hosts = append(hosts, model.DeployTaskHost{
			HostID: hh.ID, HostName: hh.Name, HostIP: hh.IP, Status: "pending",
			ParamsJSON: string(pb),
		})
	}

	taskParamsJSON, _ := json.Marshal(params)
	task := &model.DeployTask{
		TemplateID: tpl.ID, TemplateName: tpl.Name, Total: len(hosts),
		TriggerType: "manual", ParamsJSON: string(taskParamsJSON),
	}
	taskID, err := h.tplRepo.CreateTask(task, hosts)
	if err != nil {
		return 0, fmt.Errorf("创建任务失败: %w", err)
	}

	go h.execute(taskID)
	return taskID, nil
}

// hasParam 参数表里是否有非空值：用于区分「用户显式指定」与「用模板默认」。
func hasParam(m map[string]string, key string) bool {
	return strings.TrimSpace(m[key]) != ""
}

// mysqlClientImage 平台设置里的 MySQL 客户端镜像；未配置返回空串（保持模板默认）。
func (h *deployHandler) mysqlClientImage() string {
	if h.settings == nil {
		return ""
	}
	v, _ := h.settings.Get(setting.SettingMySQLClientImage)
	return strings.TrimSpace(v)
}

// Tasks GET /api/deploy/tasks
func (h *deployHandler) Tasks(c *gin.Context) {
	page, pageSize := shared.ParsePage(c)
	items, total, err := h.tplRepo.ListTasks(page, pageSize)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "查询任务失败")
		return
	}
	if items == nil {
		items = []model.DeployTask{}
	}
	resp.OK(c, resp.PageData{List: items, Total: total, Page: page, PageSize: pageSize})
}

// TaskDetail GET /api/deploy/tasks/:id
func (h *deployHandler) TaskDetail(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	task, err := h.tplRepo.GetTask(id)
	if err != nil || task == nil {
		resp.Fail(c, resp.CodeNotFound, "任务不存在")
		return
	}
	records, _ := h.tplRepo.TaskHosts(id)
	hosts := make([]model.DeployTaskHost, 0, len(records))
	for _, r := range records {
		hosts = append(hosts, r.DeployTaskHost)
	}
	resp.OK(c, gin.H{
		"id": task.ID, "template_id": task.TemplateID, "template_name": task.TemplateName,
		"status": task.Status, "total": task.Total, "success_cnt": task.SuccessCnt,
		"fail_cnt": task.FailCnt, "created_at": task.CreatedAt, "finished_at": task.FinishedAt,
		"hosts": hosts,
	})
}
