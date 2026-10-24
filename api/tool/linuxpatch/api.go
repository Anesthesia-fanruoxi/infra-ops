// api.go 漏洞修复工具（v1：RHEL 系，只出修复计划表，不执行任何升级）。
//
// 流程：选主机 → SSH 跑只读采集脚本（dnf/yum updateinfo + rpm -q）→ 解析出
// 「主机 × 公告 × 包 × 当前版本 → 修复版本」的计划表。扫描是后台任务：
// 内存注册表 + 前端轮询（照 mysql 导入进度的口径，不走 SSE——扫描不是一次请求一个流）。
//
// 为什么不做执行：一键全量升级在生产上就是事故。计划表 + 按公告粒度人工执行是 v1 口径；
// 后续如果做执行，也应先落「可回滚的升级清单」（记录旧版本），再逐公告执行。
package linuxpatch

import (
	"encoding/hex"
	"fmt"
	"sort"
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
	"infra-ops/store/repo"
)

// 注册表防内存泄漏：与 mysql 导入进度同口径。
const (
	taskKeepAlive = 30 * time.Minute
	taskMaxItems  = 16
)

// Deps 工具的依赖组合（与 redis 工具同款四件套 + 修复执行记录仓库）。
type Deps struct {
	HostRepo    *repo.HostRepo
	CredRepo    *repo.CredentialRepo
	CryptoS     *icrypto.Service
	SSHC        *sshx.Client
	ExecLogRepo *repo.PatchExecLogRepo
}

type Handler struct {
	d Deps

	mu    sync.Mutex
	tasks map[string]*scanTask
	execs map[string]*execTask // 修复执行任务（v2，见 exec.go）
}

func NewHandler(d Deps) *Handler {
	return &Handler{d: d, tasks: map[string]*scanTask{}, execs: map[string]*execTask{}}
}

// hostState 单台主机的扫描状态（进度展示用）。
type hostState struct {
	HostID         int64  `json:"host_id"`
	Name           string `json:"name"`
	IP             string `json:"ip"`
	Status         string `json:"status"` // pending / running / done / error / unsupported
	OS             string `json:"os,omitempty"`
	Count          int    `json:"count"` // 待修复公告数
	MetaMissing    bool   `json:"meta_missing,omitempty"`
	RebootRequired bool   `json:"reboot_required,omitempty"` // 有更新需重启才生效（待重启）
	Error          string `json:"error,omitempty"`
}

// planRow 计划表一行：一条公告在一个主机上的修复动作。
type planRow struct {
	HostID    int64    `json:"host_id"`
	HostName  string   `json:"host_name"`
	HostIP    string   `json:"host_ip"`
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`     // RHSA / CVE / APT
	Severity  string   `json:"severity"` // Critical / Important / Moderate / Low / Unknown
	Package   string   `json:"package"`
	Installed string   `json:"installed"`    // 当前版本（rpm -q；查不到为空）
	Fixed     string   `json:"fixed"`        // 修复版本
	Restart   bool     `json:"restart"`      // 建议升级后重启（内核/基础库）
	Impact    string   `json:"impact,omitempty"` // 升级对运行中业务的影响（如「会重启 Docker」）
	CVEs      []string `json:"cves,omitempty"` // 公告引用的 CVE 编号（老版 dnf/yum 采集不到为空）
}

// scanTask 一次扫描的后台任务。
type scanTask struct {
	Key     string
	Phase   string // running / done / error
	Total   int
	Done    int
	Failed  int
	Hosts   []hostState
	Rows    []planRow
	Message string
	Started time.Time
}

// taskView 进度快照（不含计划表行——行走 /plan 一次性拉，避免 500ms 轮询反复搬运）。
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

// scanReq POST /api/linuxpatch/scan
type scanReq struct {
	HostIDs []int64 `json:"host_ids"`
}

// StartScan POST /api/linuxpatch/scan —— 启动后台扫描，返回任务 key。
func (h *Handler) StartScan(c *gin.Context) {
	var req scanReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	ids := dedupIDs(req.HostIDs)
	if len(ids) == 0 {
		resp.Fail(c, resp.CodeBadRequest, "请先选择要扫描的主机")
		return
	}
	key := fmt.Sprintf("scan-%d", time.Now().UnixNano())
	task := &scanTask{Key: key, Phase: "running", Total: len(ids), Started: time.Now()}
	for _, id := range ids {
		task.Hosts = append(task.Hosts, hostState{HostID: id, Status: "pending"})
	}
	h.mu.Lock()
	h.evictLocked()
	h.tasks[key] = task
	h.mu.Unlock()

	// 脱离请求生命周期（用户可能切页）；scan 内部自带每主机超时（部署执行器 600s）
	go h.runScan(key, ids)
	resp.OK(c, gin.H{"key": key, "total": len(ids)})
}

// ScanProgress GET /api/linuxpatch/progress?key=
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

// ScanPlan GET /api/linuxpatch/plan?key= —— 扫描完成后的计划表（一次拉全量）。
func (h *Handler) ScanPlan(c *gin.Context) {
	key := strings.TrimSpace(c.Query("key"))
	h.mu.Lock()
	t, ok := h.tasks[key]
	var rows []planRow
	summary := gin.H{}
	if ok {
		rows = append([]planRow(nil), t.Rows...)
		if rows == nil {
			rows = []planRow{}
		}
		bySev := map[string]int{}
		restart, metaMissing := 0, 0
		for _, r := range rows {
			bySev[r.Severity]++
			if r.Restart {
				restart++
			}
		}
		for _, hs := range t.Hosts {
			if hs.MetaMissing {
				metaMissing++
			}
		}
		summary = gin.H{
			"hosts_total": t.Total, "hosts_ok": t.Done, "hosts_failed": t.Failed,
			"advisories": len(rows), "restart": restart, "by_severity": bySev,
			"meta_missing": metaMissing,
			"phase":        t.Phase, "scanned_at": t.Started.Format("2006-01-02 15:04:05"),
		}
	}
	h.mu.Unlock()
	if !ok {
		resp.Fail(c, resp.CodeNotFound, "扫描任务不存在或已过期")
		return
	}
	resp.OK(c, gin.H{"key": key, "rows": rows, "summary": summary})
}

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

func (h *Handler) appendRows(key string, rows []planRow) {
	h.mu.Lock()
	if t, ok := h.tasks[key]; ok {
		t.Rows = append(t.Rows, rows...)
	}
	h.mu.Unlock()
}

// runScan 逐主机并发扫描（结果各写各槽 + 行按主机汇总后统一入库，避免交叉锁）。
func (h *Handler) runScan(key string, ids []int64) {
	conc := sysutil.AdaptiveConcurrency(len(ids))
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	rowBuckets := make([][]planRow, len(ids))
	statuses := make([]hostState, len(ids))

	for i := range ids {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			statuses[idx] = h.scanOne(key, idx, ids[idx], &rowBuckets[idx])
		}(i)
	}
	wg.Wait()

	h.mu.Lock()
	if t, ok := h.tasks[key]; ok {
		okCount, failed := 0, 0
		var all []planRow
		for i, st := range statuses {
			t.Hosts[i] = st
			switch st.Status {
			case "done":
				okCount++
			default:
				failed++
			}
			all = append(all, rowBuckets[i]...)
		}
		sortPlan(all)
		t.Rows = all
		t.Done, t.Failed = okCount, failed
		t.Phase = "done"
	}
	h.mu.Unlock()
}

// scanOne 单主机扫描：采集 + 计划行生成（结果各写各槽，由 runScan 统一汇总）。
func (h *Handler) scanOne(key string, idx int, hostID int64, rows *[]planRow) hostState {
	h.updateHost(key, idx, func(s *hostState) { s.Status = "running" })
	st, _, rs := h.collectHost(hostID)
	*rows = append(*rows, rs...)
	return st
}

// collectHost 单主机只读采集：脚本 → 解析 → rpm -q 已装版本 → 计划行 + 主机状态。
// 扫描（scanOne）与「执行后自动验证」（verifyOne）共用这条链路，口径必须一致。
func (h *Handler) collectHost(hostID int64) (hostState, ScanParsed, []planRow) {
	st := hostState{HostID: hostID, Status: "error"}

	host, err := h.d.HostRepo.GetByID(hostID)
	if err != nil || host == nil {
		st.Error = "主机不存在（台账已删除）"
		return st, ScanParsed{}, nil
	}
	st.Name, st.IP = host.Name, host.IP

	out, err := deploy.ExecHostWith(h.d.HostRepo, h.d.CredRepo, h.d.CryptoS, h.d.SSHC, hostID, scanScript, nil)
	parsed := ParseScanOutput(out)
	switch {
	case err != nil && len(parsed.Advisories) == 0:
		st.Error = "采集失败: " + err.Error()
		return st, parsed, nil
	case parsed.ScriptErr != "":
		st.Error = parsed.ScriptErr
		return st, parsed, nil
	case parsed.PM == "":
		st.Status = "unsupported"
		st.Error = "不受支持的发行版（未找到 dnf/yum/apt-get）"
		return st, parsed, nil
	case !Supported(parsed.OS):
		st.Status = "unsupported"
		st.Error = fmt.Sprintf("发行版 %s 不在支持范围（支持 RHEL 系 / Debian / Ubuntu）", nonEmpty(parsed.OS.Pretty, parsed.OS.ID, "未知"))
		return st, parsed, nil
	}
	st.OS = osLabel(parsed)
	st.RebootRequired = parsed.RebootRequired

	if parsed.NoMeta || parsed.MetaMissing {
		st.Status = "done"
		st.MetaMissing = true
		msg := "安全元数据不可用：仓库没提供 updateinfo 公告数据（内网镜像常见只同步包、不同步公告），无法判定 CVE"
		if parsed.Pending == "yes" {
			msg += "；当前有可更新包"
		}
		st.Error = msg
		return st, parsed, nil
	}

	if len(parsed.Advisories) == 0 {
		st.Status = "done"
		switch {
		case parsed.Pending == "yes":
			st.Error = "无安全类待修复公告（有非安全类更新，可在系统侧自行处理）"
		case len(parsed.Samples) > 0:
			// 转义展示前 3 行 + 首行**归一前**前 40 字节的十六进制：
			// 同形 Unicode 字符（可打印、%q 不转义）肉眼分不清，hex 是字节级证据
			quoted := make([]string, 0, len(parsed.Samples))
			for _, s := range parsed.Samples {
				quoted = append(quoted, strconv.Quote(truncateRunes(s, 100)))
			}
			raw := []byte(parsed.Samples[0])
			if len(parsed.RawSamples) > 0 {
				raw = []byte(parsed.RawSamples[0])
			}
			if len(raw) > 40 {
				raw = raw[:40]
			}
			st.Error = fmt.Sprintf("安全公告输出未识别（公告段共 %d 行，样例：%s ｜ 首行前 40 字节 hex=%s）",
				parsed.UpdatesLines, strings.Join(quoted, " ｜ "), hex.EncodeToString(raw))
		default:
			st.Error = "无待修复公告（系统已是最新）"
		}
		return st, parsed, nil
	}

	// 已安装版本：RHEL 系按包名批量 rpm -q（去重）；apt 系当前版本已随 upgradable from 字段带回，
	// 无需第二轮采集（Debian/Ubuntu 上也没有 rpm）。
	installed := map[string]string{}
	if parsed.PM != "apt-get" {
		pkgs := make([]string, 0, len(parsed.Advisories))
		seen := map[string]bool{}
		for _, a := range parsed.Advisories {
			if !seen[a.Package] {
				seen[a.Package] = true
				pkgs = append(pkgs, a.Package)
			}
		}
		if len(pkgs) > 0 {
			if qout, qerr := deploy.ExecHostWith(h.d.HostRepo, h.d.CredRepo, h.d.CryptoS, h.d.SSHC, hostID,
				rpmQueryScript(pkgs), nil); qerr == nil || qout != "" {
				installed = ParseRpmQ(qout)
			}
		}
	}

	var rows []planRow
	for _, a := range parsed.Advisories {
		rows = append(rows, planRow{
			HostID: hostID, HostName: host.Name, HostIP: host.IP,
			ID: a.ID, Kind: a.Kind, Severity: a.Severity, Package: a.Package,
			Installed: nonEmpty(installed[a.Package], a.Installed), Fixed: a.Fixed,
			Restart: restartHint(a.Package), Impact: fixImpact(a.Package),
			CVEs: a.CVEs,
		})
	}
	st.Status = "done"
	st.Count = len(parsed.Advisories)
	return st, parsed, rows
}

// sortPlan 计划表排序：主机 → 严重级降序 → 公告编号（同主机内最严重的排最前）。
func sortPlan(rows []planRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].HostID != rows[j].HostID {
			return rows[i].HostID < rows[j].HostID
		}
		ri, rj := SeverityRank(rows[i].Severity), SeverityRank(rows[j].Severity)
		if ri != rj {
			return ri > rj
		}
		return rows[i].ID < rows[j].ID
	})
}

func osLabel(p ScanParsed) string {
	s := nonEmpty(p.OS.ID, "", "unknown")
	if p.OS.VersionID != "" {
		s += " " + p.OS.VersionID
	}
	return s
}

func nonEmpty(items ...string) string {
	for _, s := range items {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// truncateRunes 截断到 n 个字符（未识别样例的排查提示用）。
func truncateRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

func dedupIDs(ids []int64) []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
