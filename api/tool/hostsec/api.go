// api.go 主机安全审计（RHEL 兼容系）：SSH 只读采集 → 规则判定 → 报告留痕。
//
// 口径（用户拍板）：AI 永不接触主机——SSH 只执行本包内置的一段固定只读脚本
// （见 collect.go），原始文本回本地后由规则层（rules.go）判定，AI 只分析拉回来的
// 文本（ai.go，SSE 流式）。前端只能选「跑哪些主机」，没有任何入口能传自定义命令。
//
// 任务范式与 linuxpatch 一致：内存注册表 + 前端轮询（不是 SSE——扫描不是一次请求
// 一个流）；采集结果入库（hostsec_reports），报告历史可翻。
package hostsec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/api/deploy"
	icrypto "infra-ops/common/crypto"
	"infra-ops/common/resp"
	"infra-ops/common/sshx"
	"infra-ops/common/sysutil"
	"infra-ops/model"
	"infra-ops/store/repo"
	"infra-ops/store/setting"
)

const (
	taskKeepAlive = 30 * time.Minute
	taskMaxItems  = 16
)

// Deps 工具的依赖组合（与 linuxpatch 同款 + 报告仓库 + AI 配置）。
type Deps struct {
	HostRepo *repo.HostRepo
	CredRepo *repo.CredentialRepo
	CryptoS  *icrypto.Service
	SSHC     *sshx.Client
	Settings *setting.SettingsRepo
	Reports  *repo.HostsecReportRepo
}

// Handler 主机安全审计处理器。
type Handler struct {
	d Deps

	mu    sync.Mutex
	tasks map[string]*scanTask
}

// NewHandler 构造。
func NewHandler(d Deps) *Handler {
	return &Handler{d: d, tasks: map[string]*scanTask{}}
}

// hostState 单台主机的扫描状态（进度展示用）。
type hostState struct {
	HostID   int64  `json:"host_id"`
	Name     string `json:"name"`
	IP       string `json:"ip"`
	Status   string `json:"status"` // pending / running / done / error / unsupported
	OS       string `json:"os,omitempty"`
	Error    string `json:"error,omitempty"`
	ReportID int64  `json:"report_id,omitempty"`
	// 等级计数（done 时回填）：进度里就能看出「这台有没有事」，不必等报告
	Danger int `json:"danger,omitempty"`
	Warn   int `json:"warn,omitempty"`
}

// scanTask 一次扫描的后台任务。
type scanTask struct {
	Key     string
	Phase   string // running / done / error
	Total   int
	Done    int
	Failed  int
	Hosts   []hostState
	Message string
	Started time.Time

	mu      sync.Mutex
	reports map[int64]*hostReport
}

// hostReport 单台主机的完整报告（任务内存态；入库后 findings 走 hostsec_reports）。
type hostReport struct {
	HostID         int64     `json:"host_id"`
	HostName       string    `json:"host_name"`
	HostIP         string    `json:"host_ip"`
	OS             string    `json:"os"`
	Cluster        string    `json:"cluster,omitempty"`
	Role           string    `json:"role,omitempty"`
	RoleConfidence string    `json:"role_confidence,omitempty"`
	RoleEvidence   []string  `json:"role_evidence,omitempty"`
	Findings       []Finding `json:"findings"`
	MarkedAt       string    `json:"marked_at"`
	ReportID       int64     `json:"report_id,omitempty"` // 入库后的报告 id（历史可回看）
	// RawPath 本次原始采集文本的落盘位置（只保留最近一次）。历史报告从库里读，没有这个字段——
	// 那时的原始文本已被后一次分析覆盖，不能拿最新的原文冒充历史报告的原文。
	RawPath string `json:"raw_path,omitempty"`
}

// taskView 进度快照（报告走 /report 一次拉，不在 800ms 轮询里反复搬运）。
type taskView struct {
	Key       string      `json:"key"`
	Phase     string      `json:"phase"`
	Total     int         `json:"total"`
	Done      int         `json:"done"`
	Failed    int         `json:"failed"`
	Message   string      `json:"message"`
	Hosts     []hostState `json:"hosts"`
	ElapsedMs int64       `json:"elapsed_ms"`
}

// scanReq POST /api/hostsec/scan
type scanReq struct {
	HostIDs []int64 `json:"host_ids"`
}

// StartScan POST /api/hostsec/scan —— 启动后台采集，返回任务 key。
func (h *Handler) StartScan(c *gin.Context) {
	var req scanReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	ids := dedupIDs(req.HostIDs)
	if len(ids) == 0 {
		resp.Fail(c, resp.CodeBadRequest, "请先选择要审计的主机")
		return
	}
	key := fmt.Sprintf("hostsec-%d", time.Now().UnixNano())
	task := &scanTask{Key: key, Phase: "running", Total: len(ids), Started: time.Now(),
		reports: map[int64]*hostReport{}}
	for _, id := range ids {
		task.Hosts = append(task.Hosts, hostState{HostID: id, Status: "pending"})
	}
	h.mu.Lock()
	h.evictLocked()
	h.tasks[key] = task
	h.mu.Unlock()

	go h.runScan(key, ids)
	resp.OK(c, gin.H{"key": key, "total": len(ids)})
}

// ScanProgress GET /api/hostsec/progress?key=
func (h *Handler) ScanProgress(c *gin.Context) {
	key := strings.TrimSpace(c.Query("key"))
	h.mu.Lock()
	t, ok := h.tasks[key]
	var view taskView
	if ok {
		view = taskView{
			Key: t.Key, Phase: t.Phase, Total: t.Total, Done: t.Done, Failed: t.Failed,
			Message: t.Message, Hosts: append([]hostState(nil), t.Hosts...),
			ElapsedMs: time.Since(t.Started).Milliseconds(),
		}
	}
	h.mu.Unlock()
	if !ok {
		resp.OK(c, gin.H{"found": false, "active": false})
		return
	}
	resp.OK(c, gin.H{"found": true, "active": view.Phase == "running", "status": view})
}

// ScanReport GET /api/hostsec/report?key= —— 本次扫描的完整报告（一次拉全量）。
func (h *Handler) ScanReport(c *gin.Context) {
	key := strings.TrimSpace(c.Query("key"))
	h.mu.Lock()
	t, ok := h.tasks[key]
	var reports []*hostReport
	if ok {
		for _, st := range t.Hosts {
			if r, ok := t.reports[st.HostID]; ok {
				reports = append(reports, r)
			}
		}
	}
	phase := ""
	if ok {
		phase = t.Phase
	}
	h.mu.Unlock()
	if !ok {
		resp.Fail(c, resp.CodeNotFound, "扫描任务不存在或已过期")
		return
	}
	if reports == nil {
		reports = []*hostReport{}
	}
	resp.OK(c, gin.H{"key": key, "phase": phase, "reports": reports})
}

// ReportList GET /api/hostsec/reports?host_id= —— 历史报告（新→旧）。
func (h *Handler) ReportList(c *gin.Context) {
	hostID, ok := parseID(c.Query("host_id"))
	if !ok {
		resp.Fail(c, resp.CodeBadRequest, "缺少 host_id")
		return
	}
	rows, err := h.d.Reports.ListByHost(hostID, 20)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取报告历史失败: "+err.Error())
		return
	}
	if rows == nil {
		rows = []model.HostsecReport{}
	}
	resp.OK(c, gin.H{"list": rows})
}

// Latest GET /api/hostsec/latest —— 每台主机最近一次采集的摘要（列表页进入时一次拉全）。
//
// 解决「进入页面看不到任何采集状态、必须点『最近』才读」的问题：一次返回所有主机的
// 最近报告（含 danger/warn 计数），前端直接渲染状态列。
func (h *Handler) Latest(c *gin.Context) {
	raw, err := h.d.Reports.LatestByHost()
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取最近采集失败: "+err.Error())
		return
	}
	out := make(map[int64]gin.H, len(raw))
	for hostID, it := range raw {
		var fs []Finding
		_ = json.Unmarshal([]byte(it.Findings), &fs)
		danger, warn := 0, 0
		for _, f := range fs {
			switch f.Level {
			case "danger":
				danger++
			case "warn":
				warn++
			}
		}
		out[hostID] = gin.H{
			"host_id": it.HostID, "report_id": it.ReportID, "os": it.OS,
			"created_at": it.CreatedAt, "danger": danger, "warn": warn,
		}
	}
	resp.OK(c, gin.H{"map": out})
}

// ReportDetail GET /api/hostsec/report/detail?id=
func (h *Handler) ReportDetail(c *gin.Context) {
	id, ok := parseID(c.Query("id"))
	if !ok {
		resp.Fail(c, resp.CodeBadRequest, "缺少 id")
		return
	}
	m, err := h.d.Reports.GetByID(id)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取报告失败: "+err.Error())
		return
	}
	if m == nil {
		resp.Fail(c, resp.CodeNotFound, "报告不存在")
		return
	}
	resp.OK(c, m)
}

// Autostart GET /api/hostsec/autostart?host_id= —— 该主机最近一次采集的「系统自启项」清单。
//
// 不单独入库：清单是从 hostsec_snapshots 的原始文本现算的（解析很轻），
// 这样历史报告与最新快照看到的永远是同一份事实，也不会多一张要跟着采集脚本演进的表。
// 代价是「历史报告」的页签展示的是该主机**最近一次**采集的自启项——接口里带 updated_at，
// 前端如实标注时间，不冒充那份历史报告的时点。
func (h *Handler) Autostart(c *gin.Context) {
	hostID, ok := parseID(c.Query("host_id"))
	if !ok {
		resp.Fail(c, resp.CodeBadRequest, "缺少 host_id")
		return
	}
	snap, err := h.d.Reports.GetSnapshot(hostID)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取采集快照失败: "+err.Error())
		return
	}
	if snap == nil || strings.TrimSpace(snap.Raw) == "" {
		resp.OK(c, gin.H{"host_id": hostID, "updated_at": "", "items": []AutostartItem{}})
		return
	}
	items := ParseAutostart(ParseSections(snap.Raw))
	// 按来源与风险各给一份计数：前端在页签上直接显示「有没有危险项」，不用遍历。
	bySource := map[string]int{}
	danger, warn := 0, 0
	for _, it := range items {
		bySource[it.Source]++
		switch it.Risk {
		case "danger":
			danger++
		case "warn":
			warn++
		}
	}
	resp.OK(c, gin.H{
		"host_id": hostID, "updated_at": snap.UpdatedAt,
		"items": items, "counts": bySource, "danger": danger, "warn": warn,
	})
}

// ---------------- 后台采集编排 ----------------
func (h *Handler) evictLocked() {
	for k, t := range h.tasks {
		if time.Since(t.Started) > taskKeepAlive {
			delete(h.tasks, k)
		}
	}
	for len(h.tasks) >= taskMaxItems {
		oldestKey, oldestAt := "", time.Now()
		for k, t := range h.tasks {
			if oldestKey == "" || t.Started.Before(oldestAt) {
				oldestKey, oldestAt = k, t.Started
			}
		}
		delete(h.tasks, oldestKey)
	}
}

func (h *Handler) updateHost(key string, idx int, fn func(*hostState)) {
	h.mu.Lock()
	if t, ok := h.tasks[key]; ok && idx < len(t.Hosts) {
		fn(&t.Hosts[idx])
	}
	h.mu.Unlock()
}

// runScan 逐主机并发采集（照 linuxpatch：结果各写各槽，汇总后统一置 done）。
func (h *Handler) runScan(key string, ids []int64) {
	conc := sysutil.AdaptiveConcurrency(len(ids))
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			h.collectOne(key, idx, ids[idx])
		}(i)
	}
	wg.Wait()

	h.mu.Lock()
	if t, ok := h.tasks[key]; ok {
		okCount, failed := 0, 0
		for _, st := range t.Hosts {
			switch st.Status {
			case "done":
				okCount++
			default:
				failed++
			}
		}
		t.Done, t.Failed = okCount, failed
		t.Phase = "done"
	}
	h.mu.Unlock()
}

// collectOne 单主机采集：SSH 跑固定脚本 → 分段 → 规则判定 → 入库。
func (h *Handler) collectOne(key string, idx int, hostID int64) {
	h.updateHost(key, idx, func(s *hostState) { s.Status = "running" })

	host, err := h.d.HostRepo.GetByID(hostID)
	if err != nil || host == nil {
		h.failHost(key, idx, "主机不存在（台账已删除）")
		return
	}

	out, err := deploy.ExecHostWith(h.d.HostRepo, h.d.CredRepo, h.d.CryptoS, h.d.SSHC, hostID, collectScript, nil)
	if err != nil && strings.TrimSpace(out) == "" {
		h.failHost(key, idx, "采集失败: "+err.Error())
		return
	}
	// 口令/私钥掩码收口（用户口径「由后端处理」）：放在解析之前，之后所有下游——规则证据 /
	// raw.txt 落盘 / 快照入库 / AI 融合素材——拿到的都是掩码文本，明文只留在主机上。
	// 历史快照里的旧明文随下一次分析 UPSERT 自然覆盖。
	out = maskSecrets(out)
	sec := ParseSections(out)
	// 原始采集文本落盘（只保留最近一次）：SSH 拉回来的日志片段都在里面，人可随时 cat 核对；
	// 落盘失败不拦报告——报告在内存与 hostsec_reports 库里仍然完整（与「入库失败不拦报告」同一口径）。
	_ = saveRaw(hostID, out)
	osID, osPretty := parseOS(sec.Get("OS"))
	if !Supported(osID, sec.Get("OS")) {
		h.updateHost(key, idx, func(s *hostState) {
			s.Status = "unsupported"
			s.Name, s.IP = host.Name, host.IP
			s.OS = osPretty
			s.Error = "仅支持 RHEL 兼容系 7 及以上（Rocky / AlmaLinux / CentOS 7+ / RHEL 7+ / Alibaba Cloud Linux 3 / Anolis），当前 " + nonEmpty(osPretty, osID, "未知发行版")
		})
		return
	}

	findings := BuildFindings(sec, osID)
	danger, warn := 0, 0
	for _, f := range findings {
		switch f.Level {
		case "danger":
			danger++
		case "warn":
			warn++
		}
	}

	ci := detectCluster(sec)
	rep := &hostReport{
		HostID: hostID, HostName: host.Name, HostIP: host.IP,
		OS: osPretty, Cluster: ci.Cluster, Role: ci.Role,
		RoleConfidence: ci.Confidence, RoleEvidence: ci.Evidence,
		Findings: findings,
		MarkedAt: time.Now().Format("2006-01-02 15:04:05"),
	}
	m := model.HostsecReport{
		HostID: hostID, HostName: host.Name, HostIP: host.IP, OS: osPretty,
		Findings: marshalFindings(findings),
	}
	// 入库失败不拦报告展示（任务内存里还有），只是历史里少这一条——记录下来便于排查
	if id, err := h.d.Reports.Add(&m); err == nil {
		rep.ReportID = id
	}
	// 原始采集文本**按主机持久化**（用户口径：「每次分析先清空重新采集、落库」——
	// UPSERT 覆盖即清空语义）；AI 解读发送「落库文本 + 主机信息（name/ip/os）」。
	// 存库失败不拦报告——落盘的 raw.txt 仍在，界面上的报告完整。
	_ = h.d.Reports.SaveSnapshot(&model.HostsecSnapshot{
		HostID: hostID, HostName: host.Name, HostIP: host.IP, OS: osPretty,
		Raw: clipRawForDB(out),
	})

	h.mu.Lock()
	if t, ok := h.tasks[key]; ok {
		t.reports[hostID] = rep
	}
	h.mu.Unlock()
	h.updateHost(key, idx, func(s *hostState) {
		s.Status = "done"
		s.Name, s.IP, s.OS = host.Name, host.IP, osPretty
		s.Danger, s.Warn = danger, warn
	})
}

func (h *Handler) failHost(key string, idx int, msg string) {
	h.updateHost(key, idx, func(s *hostState) { s.Status = "error"; s.Error = msg })
}

// ---------------- 原始采集文本落盘 ----------------

// rawDBCap 入库原始文本上限：采集端已按段限流（单段 head/字节上限），这里是入库兜底，
// 防「某段模板异常膨胀」把库撑大。AI 融合素材另有更紧的 64KB 封顶（fuseMaterial 按优先级取段）。
const rawDBCap = 512 << 10

// clipRawForDB 原始文本入库封顶。
func clipRawForDB(out string) string {
	if len(out) <= rawDBCap {
		return out
	}
	return out[:rawDBCap] + "\n…（原始文本超 512KB，已截断）"
}

// rawDir 单主机原始文本的落盘目录。相对路径，进程启动时已 chdir 到用户数据目录
// （Windows: %APPDATA%\infra-ops），所以最终落在 <数据目录>/data/hostsec/<host_id>/latest/。
// 固定用 latest 子目录：每次分析前整目录清掉，天然只保留最近一次，不会随分析次数涨磁盘。
func rawDir(hostID int64) string {
	return filepath.Join("data", "hostsec", strconv.FormatInt(hostID, 10), "latest")
}

// saveRaw 把本次 SSH 采集回来的文本落盘（内容与 ParseSections 的输入一致，含各段日志片段，
// 方便人工核对；口令/私钥已由 maskSecrets 掩码，明文只在主机上；不拆文件、不塞进 SQLite——
// 报告已存 findings JSON，原始文本量大，进库只会让库膨胀且不便查阅）。
func saveRaw(hostID int64, out string) error {
	dir := rawDir(hostID)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "raw.txt"), []byte(out), 0o600)
}

// ---------------- 小工具 ----------------

func dedupIDs(in []int64) []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(in))
	for _, v := range in {
		if v > 0 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func parseID(s string) (int64, bool) {
	var v int64
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &v); err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

// parseOS 解析 OS 段（新版 ID|VERSION_ID|PLATFORM_ID|PRETTY_NAME，旧版 ID|PRETTY_NAME）。
func parseOS(out string) (id, pretty string) {
	o := parseOSRelease(out)
	return o.ID, o.Pretty
}

func nonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
