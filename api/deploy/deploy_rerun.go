// 失败任务重新运行：把原任务的变量与自定义配置还原成新建向导的回填数据。
//
// 只做「读」：不改任务、不落新任务。重新运行仍走 POST /deploy/run 新建一条执行记录，
// 这样每次重跑都有独立的日志与结果，原任务的失败现场不会被覆盖。
package deploy

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/common/resp"
	"infra-ops/model"
	"infra-ops/store/repo"
)

// rerunHost 重新运行时回填到向导的单台主机数据。
type rerunHost struct {
	HostID   int64             `json:"host_id"`
	HostName string            `json:"host_name"`
	HostIP   string            `json:"host_ip"`
	Status   string            `json:"status"`
	Params   map[string]string `json:"params"` // 仅模板声明过的变量，已是「模板默认 < 任务 < 主机」合并后的值
}

// rerunPlan 重新运行向导的回填数据。
//
// 不把任务里存的原始 params_json 直接丢给前端，是因为里面混着平台内部保留键
// （__cfg.* 自定义配置、平台设置注入的 client_image 等），而且主机级覆盖与
// 任务级默认在落库时已经被合并，前端无从区分。这里按模板声明重新归类。
type rerunPlan struct {
	TaskID        int64                        `json:"task_id"`
	TemplateID    int64                        `json:"template_id"`
	TemplateName  string                       `json:"template_name"`
	Status        string                       `json:"status"`
	Hosts         []rerunHost                  `json:"hosts"`
	Configs       map[string]string            `json:"configs"`         // 所有主机取值一致的配置 → 任务级
	HostConfigs   map[string]map[string]string `json:"host_configs"`    // 取值不一致的配置 → 主机级覆盖
	FailedHostIDs []int64                      `json:"failed_host_ids"` // 前端默认只勾选这些主机
}

// Rerun GET /api/deploy/tasks/:id/rerun：读取原任务配置，供向导回填后重新运行。
func (h *deployHandler) Rerun(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	task, err := h.tplRepo.GetTask(id)
	if err != nil || task == nil {
		resp.Fail(c, resp.CodeNotFound, "任务不存在")
		return
	}
	tpl, err := h.tplRepo.GetTemplate(task.TemplateID)
	if err != nil || tpl == nil {
		resp.Fail(c, resp.CodeBadRequest, "原模板已被删除，无法重新运行")
		return
	}
	records, err := h.tplRepo.TaskHosts(id)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "读取任务主机失败")
		return
	}
	resp.OK(c, buildRerunPlan(task, records, tpl))
}

// buildRerunPlan 从任务主机记录里还原向导需要的三块内容：变量、任务级配置、主机级配置。
// 参数按模板变量表过滤；自定义配置按「所有主机取值是否一致」归位到任务级或主机级，
// 保证重新渲染后的结果与原任务完全一致。
func buildRerunPlan(task *model.DeployTask, records []repo.HostRecord, tpl *model.DeployTemplate) rerunPlan {
	plan := rerunPlan{
		TaskID:        task.ID,
		TemplateID:    tpl.ID,
		TemplateName:  tpl.Name,
		Status:        task.Status,
		Hosts:         make([]rerunHost, 0, len(records)),
		Configs:       map[string]string{},
		HostConfigs:   map[string]map[string]string{},
		FailedHostIDs: []int64{},
	}

	varNames := map[string]bool{}
	if vars, err := parseVariables(tpl.Variables); err == nil {
		for _, v := range vars {
			varNames[v.Name] = true
		}
	}
	cfgKeys := map[string]bool{}
	var cfgList []model.TemplateConfig
	if cfgs, err := parseConfigs(tpl.Configs); err == nil {
		cfgList = cfgs
		for _, c := range cfgs {
			if c.Key != "" {
				cfgKeys[c.Key] = true
			}
		}
	}

	perHostCfg := make([]map[string]string, 0, len(records))
	for _, r := range records {
		raw := map[string]string{}
		if s := strings.TrimSpace(r.ParamsJSON); s != "" {
			_ = json.Unmarshal([]byte(s), &raw) // 历史脏数据按空参数处理，不阻断重跑
		}
		params := map[string]string{}
		cfgs := map[string]string{}
		for k, v := range raw {
			if strings.HasPrefix(k, cfgParamPrefix) {
				if key := strings.TrimPrefix(k, cfgParamPrefix); cfgKeys[key] {
					cfgs[key] = v
				}
				continue
			}
			if varNames[k] {
				params[k] = v
			}
		}
		if r.Status == "failed" {
			plan.FailedHostIDs = append(plan.FailedHostIDs, r.HostID)
		}
		plan.Hosts = append(plan.Hosts, rerunHost{
			HostID: r.HostID, HostName: r.HostName, HostIP: r.HostIP,
			Status: r.Status, Params: params,
		})
		perHostCfg = append(perHostCfg, cfgs)
	}

	for _, c := range cfgList {
		if c.Key == "" || len(records) == 0 {
			continue
		}
		first := perHostCfg[0][c.Key]
		same := true
		for i := 1; i < len(perHostCfg); i++ {
			if perHostCfg[i][c.Key] != first {
				same = false
				break
			}
		}
		if same {
			if strings.TrimSpace(first) != "" {
				plan.Configs[c.Key] = first
			}
			continue
		}
		for i, r := range records {
			if v := perHostCfg[i][c.Key]; strings.TrimSpace(v) != "" {
				key := strconv.FormatInt(r.HostID, 10)
				if plan.HostConfigs[key] == nil {
					plan.HostConfigs[key] = map[string]string{}
				}
				plan.HostConfigs[key][c.Key] = v
			}
		}
	}
	return plan
}
