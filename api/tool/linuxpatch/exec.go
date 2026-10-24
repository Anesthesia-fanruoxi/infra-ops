// exec.go 漏洞修复执行（v2）：按公告粒度远程执行 dnf upgrade --advisory=…。
//
// 生产安全护栏（用户口径：「直接在服务器上执行，拦截需要重启的就好」）：
//   - 需重启的公告默认**拦截**（include_restart 显式开启才执行；判定 = 该公告在主机上
//     任一包命中 restartHint，与计划表展示口径一致）——生产机不能重启，不重启则修复不生效；
//   - 只执行本次扫描结果里真实存在的公告：前端传来集合与服务端扫描行求交集，
//     未知公告号直接丢弃（不信任客户端输入）；
//   - 公告号经白名单字符校验后才进脚本——这是「远程数据 → shell 脚本」的第一条通路，
//     仓库元数据被污染时公告号里可能夹带 shell 元字符，必须防注入；
//   - 按块（execChunkSize 条/块）执行：每块一条 dnf 命令（逗号列表），失败块隔离、
//     进度按块上报，单块失败不拖垮整台主机；
//   - 收尾回传 dnf history 事务号：出问题可在主机上用 dnf history undo <id> 回退。
//
// 任务范式与扫描一致：内存注册表 + 前端轮询（800ms），同一时间只允许一个执行任务在跑。
package linuxpatch

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/api/deploy"
	"infra-ops/common/resp"
	"infra-ops/common/sysutil"
	"infra-ops/model"
)

// execChunkSize 每块公告数：块内合并为一条 dnf 命令（一次事务加载元数据），
// 20 条/块在「单台 600s 执行超时」内留有充分余量，失败影响面也可控。
const execChunkSize = 20

// advisoryIDRe 公告号白名单：RLSA-2025:10379 / CVE-2026-4631 / ELSA-2024-1234v2 形态。
// 只放行这条通路需要的字符，shell 元字符（空格 ; $ ` " ' | & 等）一律进不来。
var advisoryIDRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._:+-]*$`)

// execReqHost 前端指定的「主机 → 公告集合」（来自当前筛选视图，服务端会再做交集与拦截）。
type execReqHost struct {
	HostID int64    `json:"host_id"`
	IDs    []string `json:"ids"`
}

type execReqBody struct {
	Key            string        `json:"key"`
	Hosts          []execReqHost `json:"hosts"`
	IncludeRestart bool          `json:"include_restart"`
}

// execHostState 单台主机的执行状态（进度展示用）。
type execHostState struct {
	HostID     int64  `json:"host_id"`
	Name       string `json:"name"`
	IP         string `json:"ip"`
	Status     string `json:"status"` // pending / running / done / error
	Advisories int    `json:"advisories"`
	Chunks     int    `json:"chunks"`
	ChunkNow   int    `json:"chunk_now"`
	OK         int    `json:"ok"`   // 成功块数
	Fail       int    `json:"fail"` // 失败块数
	HistoryID  string `json:"history_id,omitempty"`
	LogTail    string `json:"log_tail,omitempty"` // 最近输出（诊断用，截尾保留）
	Error      string `json:"error,omitempty"`
	// 自动验证（执行后重扫比对）
	Verifying      bool   `json:"verifying,omitempty"`
	Verified       int    `json:"verified,omitempty"`       // 已验证修复的公告数
	StillPending   int    `json:"still_pending,omitempty"`  // 执行后仍在待修复列表里的公告数
	RebootRequired bool   `json:"reboot_required,omitempty"` // 待重启：内核/基础库已更新，重启后生效
	RebootHint     string `json:"reboot_hint,omitempty"`
	VerifyError    string `json:"verify_error,omitempty"`
}

// execChunkResult 一块的执行结果（含审计留档字段：命令原文、退出码、输出尾、事务号、起止与耗时）。
type execChunkResult struct {
	Index      int      `json:"index"` // 1 起
	IDs        []string `json:"ids"`
	Cmd        string   `json:"cmd"`
	OK         bool     `json:"ok"`
	NoOp       bool     `json:"no_op,omitempty"` // dnf 报 "Nothing to do"：元数据列了公告但仓库里没有可装更新（镜像不同步常见）
	RC         int      `json:"rc"`
	Tail       string   `json:"tail"` // 该块输出尾部（失败排查用）
	HistoryID  string   `json:"history_id,omitempty"`
	StartedAt  string   `json:"started_at"` // 主机侧本地时间
	DurationMs int64    `json:"duration_ms"`
}

// execHostResult 单台主机的完整执行结果（/execute/result 用）。
type execHostResult struct {
	HostID    int64             `json:"host_id"`
	Name      string            `json:"name"`
	IP        string            `json:"ip"`
	Error     string            `json:"error,omitempty"`
	HistoryID string            `json:"history_id,omitempty"`
	Chunks    []execChunkResult `json:"chunks"`
	// 自动验证（执行后重扫比对）
	Verified       int      `json:"verified"`
	StillPending   []string `json:"still_pending,omitempty"`
	RebootRequired bool     `json:"reboot_required,omitempty"`
	RebootHint     string   `json:"reboot_hint,omitempty"`
	VerifyError    string   `json:"verify_error,omitempty"`
}

// diffFixed 自动验证比对：执行过的公告集合 vs 重扫后的待修复集合。
// 不在新待修复列表里 = 已验证修复；仍在 = 未生效（失败块 / 依赖未满足等）。
func diffFixed(executed []string, pending map[string]bool) (fixed, still []string) {
	for _, id := range executed {
		if pending[id] {
			still = append(still, id)
		} else {
			fixed = append(fixed, id)
		}
	}
	return fixed, still
}

// execHostPlan 一台主机的执行计划（服务端过滤后的最终集合）。
type execHostPlan struct {
	HostID int64
	Name   string
	IP     string
	IDs    []string
}

type execTask struct {
	Key     string
	Phase   string // running / done / error
	Total   int
	Done    int
	Failed  int
	Hosts   []execHostState
	Results []execHostResult
	Message string
	Started time.Time
}

// filterExecIDs 服务端护栏：请求的公告号必须存在于该主机的扫描行（交集），
// 需重启的公告默认拦截（includeRestart 显式放开）。返回过滤后的公告号与拦截数。
func filterExecIDs(rows []planRow, hostID int64, want []string, includeRestart bool) ([]string, int) {
	restartAny := map[string]bool{}
	known := map[string]bool{}
	for _, r := range rows {
		if r.HostID != hostID {
			continue
		}
		if !known[r.ID] {
			known[r.ID] = true
		}
		if r.Restart {
			restartAny[r.ID] = true
		}
	}
	var ids []string
	blocked := 0
	seen := map[string]bool{}
	for _, id := range want {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || !advisoryIDRe.MatchString(id) || !known[id] {
			continue
		}
		seen[id] = true
		if restartAny[id] && !includeRestart {
			blocked++
			continue
		}
		ids = append(ids, id)
	}
	return ids, blocked
}

// chunkIDs 按 execChunkSize 切块。
func chunkIDs(ids []string) [][]string {
	var out [][]string
	for i := 0; i < len(ids); i += execChunkSize {
		end := i + execChunkSize
		if end > len(ids) {
			end = len(ids)
		}
		out = append(out, ids[i:end])
	}
	return out
}

// buildExecScript 生成单台主机的执行脚本：每块一条升级命令（RHEL 系 dnf/yum upgrade --advisory=… /
// Debian/Ubuntu 系 apt-get install --only-upgrade），块前后打时间戳（主机侧本地时间 + epoch，
// 耗时按 epoch 差算）、块后探测 dnf 事务号（回退用，apt 无等价机制留空）。
// 调用方保证 ids 已过白名单；脚本里唯一改变系统的动作就是升级。
func buildExecScript(chunks [][]string) string {
	var b strings.Builder
	b.WriteString("export LC_ALL=C\n")
	b.WriteString("PM=\"\"; command -v dnf >/dev/null 2>&1 && PM=dnf; [ -z \"$PM\" ] && command -v yum >/dev/null 2>&1 && PM=yum; [ -z \"$PM\" ] && command -v apt-get >/dev/null 2>&1 && PM=apt-get\n")
	b.WriteString("if [ -z \"$PM\" ]; then echo '===EXEC-ERR===未找到 dnf/yum/apt-get（不受支持的发行版）'; exit 0; fi\n")
	b.WriteString("echo \"===EXEC-PM===$PM===\"\n")
	b.WriteString("echo '===EXEC-START==='\n")
	for i, ids := range chunks {
		fmt.Fprintf(&b, "echo \"===CHUNK %d/%d START $(date +%%s) $(date '+%%F %%T')===\"\n", i+1, len(chunks))
		b.WriteString("if [ \"$PM\" = \"apt-get\" ]; then\n")
		// 非交互 + 配置文件冲突保留既有（无人值守升级的标准姿势；仍是升级动作，不违铁律）
		fmt.Fprintf(&b, "  DEBIAN_FRONTEND=noninteractive $PM -y -o Dpkg::Use-Pty=0 -o Dpkg::Options::=--force-confold install --only-upgrade %s 2>&1\n", strings.Join(ids, " "))
		b.WriteString("else\n")
		fmt.Fprintf(&b, "  $PM -y upgrade --advisory=%s 2>&1\n", strings.Join(ids, ","))
		b.WriteString("fi\n")
		fmt.Fprintf(&b, "RC=$?; echo \"===CHUNK-RC %d $RC END $(date +%%s)===\"\n", i+1)
		fmt.Fprintf(&b, "$PM -q history list 2>/dev/null | awk 'NR>2 && /^[ ]*[0-9]+[ ]*[|]/ {print \"===CHUNK-HIST %d \" $1; exit}'\n", i+1)
	}
	b.WriteString("echo '===HISTORY==='; $PM -q history list 2>/dev/null | head -n 5\n")
	b.WriteString("echo '===EXEC-DONE==='\n")
	return b.String()
}

// execCmdFor 构造块记录里的命令原文（宿主机实际用 dnf/yum/apt-get，由 PM 探测段给出）。
func execCmdFor(pm string, ids []string) string {
	if pm == "" {
		pm = "dnf"
	}
	if pm == "apt-get" {
		return "apt-get -y install --only-upgrade " + strings.Join(ids, " ")
	}
	return pm + " -y upgrade --advisory=" + strings.Join(ids, ",")
}

// execParsed 执行输出解析结果。
type execParsed struct {
	Chunks    []execChunkResult
	PM        string
	HistoryID string // 收尾段的最近事务（主机级）
}

var (
	execPMRe    = regexp.MustCompile(`^===EXEC-PM===(.+)===$`)
	execChunkRe = regexp.MustCompile(`^===CHUNK (\d+)/\d+ START (\d+) (.+)===$`)
	execRCRe    = regexp.MustCompile(`^===CHUNK-RC (\d+) (\d+) END (\d+)===$`)
	execHistRe  = regexp.MustCompile(`^===CHUNK-HIST (\d+) (\S+)===$`)
	historyRe   = regexp.MustCompile(`^\s*(\d+)\s*\|`)
)

// parseExecOutput 解析执行脚本输出：块结果（含命令/退出码/输出尾/事务号/起止与耗时）+ dnf 事务号。
// plan 是下发时的分块（用于回填公告号与块数——解析只认标记，不猜）。
func parseExecOutput(out string, plan [][]string) execParsed {
	p := execParsed{}
	section := ""
	var buf []string
	startEpochs := map[int]int64{}
	startAts := map[int]string{}

	flush := func(idx, rc, endEpoch int) {
		if idx < 1 || idx > len(plan) {
			return
		}
		var dur int64
		if s, ok := startEpochs[idx]; ok && endEpoch > 0 && int64(endEpoch) > s {
			dur = (int64(endEpoch) - s) * 1000
		}
		tail := strings.TrimSpace(strings.Join(buf, "\n"))
		// 保留完整块输出（不做字节截断）：明细要能「打全」——dnf 的 Verifying/Upgraded 清单本身就是
		// 排查依据，裁尾会把开头切在行中间。总量上限由 ExecHostWith 的单机输出缓冲（1MB）兜底。
		p.Chunks = append(p.Chunks, execChunkResult{
			Index: idx, IDs: append([]string(nil), plan[idx-1]...),
			Cmd: execCmdFor(p.PM, plan[idx-1]),
			OK:  rc == 0, NoOp: rc == 0 && strings.Contains(tail, "Nothing to do"),
			RC: rc, Tail: tail,
			StartedAt: startAts[idx], DurationMs: dur,
		})
	}

	for _, raw := range strings.Split(out, "\n") {
		line := normalizeSource(strings.TrimRight(raw, "\r"))
		if m := execPMRe.FindStringSubmatch(line); m != nil {
			p.PM = strings.TrimSpace(m[1])
			continue
		}
		if m := execChunkRe.FindStringSubmatch(line); m != nil {
			idx, _ := strconv.Atoi(m[1])
			startEpochs[idx], _ = strconv.ParseInt(m[2], 10, 64)
			startAts[idx] = m[3]
			buf = nil
			section = "chunk"
			continue
		}
		if m := execRCRe.FindStringSubmatch(line); m != nil {
			idx, _ := strconv.Atoi(m[1])
			rc, _ := strconv.Atoi(m[2])
			endEpoch, _ := strconv.Atoi(m[3])
			flush(idx, rc, endEpoch)
			buf = nil
			section = ""
			continue
		}
		if m := execHistRe.FindStringSubmatch(line); m != nil {
			idx, _ := strconv.Atoi(m[1])
			for i := len(p.Chunks) - 1; i >= 0; i-- {
				if p.Chunks[i].Index == idx {
					p.Chunks[i].HistoryID = m[2]
					break
				}
			}
			continue
		}
		switch line {
		case "===HISTORY===":
			section = "history"
			continue
		case "===EXEC-START===", "===EXEC-DONE===":
			section = ""
			continue
		}
		switch section {
		case "chunk":
			buf = append(buf, line)
		case "history":
			if p.HistoryID == "" {
				if m := historyRe.FindStringSubmatch(line); m != nil {
					p.HistoryID = m[1]
				}
			}
		}
	}
	return p
}

// StartExec POST /api/linuxpatch/execute —— 启动后台执行，返回任务 key。
func (h *Handler) StartExec(c *gin.Context) {
	var req execReqBody
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	req.Key = strings.TrimSpace(req.Key)
	if req.Key == "" || len(req.Hosts) == 0 {
		resp.Fail(c, resp.CodeBadRequest, "缺少扫描任务 key 或执行主机")
		return
	}

	h.mu.Lock()
	// 同一时间只允许一个执行任务（升级是重量级写操作，串行化便于观察与回退）
	for _, t := range h.execs {
		if t.Phase == "running" {
			h.mu.Unlock()
			resp.Fail(c, resp.CodeBadRequest, "已有修复执行在跑，等它结束再发起")
			return
		}
	}
	scan, ok := h.tasks[req.Key]
	var rows []planRow
	if ok {
		rows = append(rows, scan.Rows...)
	}
	h.mu.Unlock()
	if !ok {
		resp.Fail(c, resp.CodeNotFound, "扫描任务不存在或已过期，请重新生成修复计划")
		return
	}

	// 服务端过滤：交集 + 重启拦截 + 白名单校验
	var plan []execHostPlan
	blockedTotal := 0
	for _, hh := range req.Hosts {
		ids, blocked := filterExecIDs(rows, hh.HostID, hh.IDs, req.IncludeRestart)
		blockedTotal += blocked
		if len(ids) == 0 {
			continue
		}
		name, ip := "", ""
		for _, r := range rows {
			if r.HostID == hh.HostID {
				name, ip = r.HostName, r.HostIP
				break
			}
		}
		plan = append(plan, execHostPlan{HostID: hh.HostID, Name: name, IP: ip, IDs: ids})
	}
	if len(plan) == 0 {
		resp.Fail(c, resp.CodeBadRequest, "没有可执行的公告（可能都被重启拦截或不属于该扫描）")
		return
	}
	sort.Slice(plan, func(i, j int) bool { return plan[i].HostID < plan[j].HostID })

	key := fmt.Sprintf("exec-%d", time.Now().UnixNano())
	task := &execTask{Key: key, Phase: "running", Total: len(plan), Started: time.Now()}
	advisories := 0
	for _, p := range plan {
		chunks := chunkIDs(p.IDs)
		task.Hosts = append(task.Hosts, execHostState{
			HostID: p.HostID, Name: p.Name, IP: p.IP, Status: "pending",
			Advisories: len(p.IDs), Chunks: len(chunks),
		})
		advisories += len(p.IDs)
	}
	h.mu.Lock()
	h.evictExecsLocked()
	h.execs[key] = task
	h.mu.Unlock()

	go h.runExec(key, plan, req.IncludeRestart)
	resp.OK(c, gin.H{"key": key, "hosts": len(plan), "advisories": advisories, "blocked": blockedTotal})
}

// ExecProgress GET /api/linuxpatch/execute/progress?key=
func (h *Handler) ExecProgress(c *gin.Context) {
	key := strings.TrimSpace(c.Query("key"))
	h.mu.Lock()
	t, ok := h.execs[key]
	var view execTask
	if ok {
		view = execTask{
			Key: t.Key, Phase: t.Phase, Total: t.Total, Done: t.Done, Failed: t.Failed,
			Message: t.Message, Hosts: append([]execHostState(nil), t.Hosts...),
			Started: t.Started,
		}
	}
	h.mu.Unlock()
	if !ok {
		resp.OK(c, gin.H{"found": false, "active": false})
		return
	}
	resp.OK(c, gin.H{
		"found": true, "active": view.Phase == "running",
		"status": gin.H{
			"key": view.Key, "phase": view.Phase, "total": view.Total, "done": view.Done,
			"failed": view.Failed, "message": view.Message, "hosts": view.Hosts,
			"elapsed_ms": time.Since(view.Started).Milliseconds(),
		},
	})
}

// ExecResult GET /api/linuxpatch/execute/result?key= —— 执行完成后的明细（一块不漏）。
func (h *Handler) ExecResult(c *gin.Context) {
	key := strings.TrimSpace(c.Query("key"))
	h.mu.Lock()
	t, ok := h.execs[key]
	var hosties []execHostResult
	phase := ""
	if ok {
		hosties = append(hosties, t.Results...)
		if hosties == nil {
			hosties = []execHostResult{}
		}
		phase = t.Phase
	}
	h.mu.Unlock()
	if !ok {
		resp.Fail(c, resp.CodeNotFound, "执行任务不存在或已过期")
		return
	}
	resp.OK(c, gin.H{"key": key, "phase": phase, "hosts": hosties})
}

func (h *Handler) evictExecsLocked() {
	for k, t := range h.execs {
		if time.Since(t.Started) > taskKeepAlive {
			delete(h.execs, k)
		}
	}
	for len(h.execs) >= taskMaxItems {
		oldestKey, oldestAt := "", time.Now()
		for k, t := range h.execs {
			if oldestKey == "" || t.Started.Before(oldestAt) {
				oldestKey, oldestAt = k, t.Started
			}
		}
		delete(h.execs, oldestKey)
	}
}

// updateExec 按主机下标更新执行状态（短临界区）。
func (h *Handler) updateExec(key string, idx int, fn func(*execHostState)) {
	h.mu.Lock()
	if t, ok := h.execs[key]; ok && idx < len(t.Hosts) {
		fn(&t.Hosts[idx])
	}
	h.mu.Unlock()
}

// appendExecLog 追加主机输出尾部（截尾保留 8KB，诊断用）。
func (h *Handler) appendExecLog(key string, idx int, chunk string) {
	h.mu.Lock()
	if t, ok := h.execs[key]; ok && idx < len(t.Hosts) {
		tail := t.Hosts[idx].LogTail + chunk
		if len(tail) > 8<<10 {
			tail = tail[len(tail)-(8<<10):]
		}
		t.Hosts[idx].LogTail = tail
	}
	h.mu.Unlock()
}

// runExec 并发执行各主机（并发度与扫描一致），结果各写各槽后统一汇总。
func (h *Handler) runExec(key string, plan []execHostPlan, includeRestart bool) {
	conc := sysutil.AdaptiveConcurrency(len(plan))
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	results := make([]execHostResult, len(plan))
	states := make([]execHostState, len(plan))

	for i := range plan {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx], states[idx] = h.execHost(key, idx, plan[idx], includeRestart)
		}(i)
	}
	wg.Wait()

	h.mu.Lock()
	if t, ok := h.execs[key]; ok {
		okCount, failed := 0, 0
		for i, st := range states {
			t.Hosts[i] = st
			if st.Status == "done" {
				okCount++
			} else {
				failed++
			}
		}
		t.Results = results
		t.Done, t.Failed = okCount, failed
		t.Phase = "verifying" // 进入自动验证阶段
	}
	h.mu.Unlock()

	// 自动验证（用户口径「每次执行修复之后自行验证，需要重启的则提示需要重启，并且显示待重启」）：
	// 对执行过的主机重跑只读扫描，比对执行过的公告是否已修复、检测待重启，并刷新计划表。
	var vwg sync.WaitGroup
	for i := range plan {
		vwg.Add(1)
		go func(idx int) {
			defer vwg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			h.verifyOne(key, idx, plan[idx])
		}(i)
	}
	vwg.Wait()

	h.mu.Lock()
	if t, ok := h.execs[key]; ok {
		rebootN := 0
		for i := range t.Hosts {
			t.Hosts[i].Verifying = false
			if t.Hosts[i].RebootRequired {
				rebootN++
			}
		}
		t.Phase = "done"
		switch {
		case t.Failed > 0:
			t.Message = fmt.Sprintf("%d 台执行有失败块，看结果明细", t.Failed)
		case rebootN > 0:
			t.Message = fmt.Sprintf("执行完成并已自动验证；%d 台需重启生效（待重启，重启由人工安排）", rebootN)
		}
	}
	h.mu.Unlock()
}

// verifyTrustworthy 自动验证的可信门槛：只有本轮扫描确实给出了可靠的「待修复集合」才做比对——
// 采集失败 / 元数据缺失 / 公告段有输出但一行都没识别出来（可能是格式漂移）都不能宣称「已修复」。
// 注意：parsed.Samples 是公告段**前 3 行的常规留样**（主机有任意待修复公告就非空），不是异常信号，
// 不能拿来当不可信判据 —— 线上踩过：把它当异常导致「验证扫描未完成」每次误报。
func verifyTrustworthy(st hostState, parsed ScanParsed) bool {
	unrecognized := len(parsed.Advisories) == 0 && len(parsed.Samples) > 0
	return st.Status == "done" && !st.MetaMissing && !unrecognized
}

// verifyOne 单主机自动验证：重跑只读扫描（collectHost，与扫描同口径）——
// ① 执行过的公告是否已从待修复列表消失（已修复）；② 是否需要重启（待重启标记）；
// ③ 用新扫描结果整体替换该主机在计划表里的行（修好的消失、新出现的进表）。
func (h *Handler) verifyOne(key string, idx int, p execHostPlan) {
	h.updateExec(key, idx, func(s *execHostState) { s.Verifying = true })

	st, parsed, newRows := h.collectHost(p.HostID)
	trustworthy := verifyTrustworthy(st, parsed)
	var fixed, still []string
	if trustworthy {
		pending := map[string]bool{}
		for _, a := range parsed.Advisories {
			pending[a.ID] = true
		}
		fixed, still = diffFixed(p.IDs, pending)
	}

	// 刷新计划表：该主机行整体替换 + 重排；扫描任务的该主机状态同步更新（含待重启标记）
	h.mu.Lock()
	if t := h.tasks[key]; t != nil {
		kept := make([]planRow, 0, len(t.Rows))
		for _, r := range t.Rows {
			if r.HostID != p.HostID {
				kept = append(kept, r)
			}
		}
		t.Rows = append(kept, newRows...)
		sortPlan(t.Rows)
		for i := range t.Hosts {
			if t.Hosts[i].HostID == p.HostID {
				t.Hosts[i] = st
			}
		}
	}
	h.mu.Unlock()

	verifyErr := ""
	if !trustworthy {
		verifyErr = nonEmpty(st.Error, "验证扫描未完成；本次修复结果未能确认")
	}
	rebootHint := ""
	if parsed.RebootRequired {
		rebootHint = "有已安装的更新（内核/基础库）需重启才生效，重启前漏洞仍存在；重启由人工安排（本工具不执行重启）"
	}

	h.updateExec(key, idx, func(s *execHostState) {
		s.Verifying = false
		s.Verified, s.StillPending = len(fixed), len(still)
		s.RebootRequired, s.RebootHint = parsed.RebootRequired, rebootHint
		s.VerifyError = verifyErr
	})
	h.mu.Lock()
	if t := h.execs[key]; t != nil && idx < len(t.Results) {
		t.Results[idx].Verified = len(fixed)
		t.Results[idx].StillPending = still
		t.Results[idx].RebootRequired = parsed.RebootRequired
		t.Results[idx].RebootHint = rebootHint
		t.Results[idx].VerifyError = verifyErr
	}
	h.mu.Unlock()
}

// execHost 单台主机执行：生成脚本 → 执行（输出实时进尾部缓冲）→ 解析块结果与事务号 →
// 按块持久留档（审计页「修复记录」，无论成败）。
func (h *Handler) execHost(key string, idx int, p execHostPlan, includeRestart bool) (execHostResult, execHostState) {
	h.updateExec(key, idx, func(s *execHostState) { s.Status = "running" })
	res := execHostResult{HostID: p.HostID, Name: p.Name, IP: p.IP}
	st := execHostState{
		HostID: p.HostID, Name: p.Name, IP: p.IP, Status: "error",
		Advisories: len(p.IDs), Chunks: len(chunkIDs(p.IDs)),
	}

	chunks := chunkIDs(p.IDs)
	seq := 0
	out, err := deploy.ExecHostWith(h.d.HostRepo, h.d.CredRepo, h.d.CryptoS, h.d.SSHC, p.HostID,
		buildExecScript(chunks), func(chunk string) {
			seq++
			h.appendExecLog(key, idx, chunk)
			// 流式落库（用户口径「直接流式写入本地数据库」）：边流边追加分片，
			// 关闭/崩溃不丢已产出日志，也绕开会话快照的 1MB 上限；落库失败不阻断执行。
			if h.d.ExecLogRepo != nil {
				_ = h.d.ExecLogRepo.AppendOutput(key, p.HostID, seq, chunk)
			}
		})
	// 解析优先用落库拼回的完整输出（无上限）；落库不可用/为空时回退会话快照
	parsed := parseExecOutput(h.execFullOutput(key, p.HostID, out), chunks)
	res.Chunks = parsed.Chunks
	res.HistoryID = parsed.HistoryID
	st.HistoryID = parsed.HistoryID
	for _, ck := range parsed.Chunks {
		if ck.OK {
			st.OK++
		} else {
			st.Fail++
		}
	}
	st.ChunkNow = len(parsed.Chunks)

	// 审计留档：每块一行；会话级失败（一块都没跑到）也留一行（发起过执行必有痕迹）
	logErr := h.recordExecLogs(key, p, parsed, includeRestart, err)
	if logErr != nil && res.Error == "" {
		res.Error = "执行记录落库失败: " + logErr.Error()
	}
	// 成功转存成按块记录后清掉落库分片；失败/异常时保留分片供事后取证（保留期统一回收）
	if logErr == nil && len(parsed.Chunks) > 0 && h.d.ExecLogRepo != nil {
		_ = h.d.ExecLogRepo.DropOutput(key, p.HostID)
	}

	switch {
	case err != nil && len(parsed.Chunks) == 0:
		res.Error = "执行失败: " + err.Error()
		st.Error = res.Error
		return res, st
	case err != nil:
		res.Error = "执行中断: " + err.Error()
		st.Error = res.Error
	case len(parsed.Chunks) < len(chunks):
		st.Error = "输出不完整（块数少于预期），按失败处理"
		res.Error = st.Error
	}
	if st.Error != "" {
		return res, st
	}
	st.Status = "done"
	return res, st
}

// execFullOutput 取本次执行的完整输出：优先用流式落库拼回的内容（无上限、崩溃也不丢），
// 落库不可用或为空时回退会话快照（有 1MB 上限，超限会截尾——块结束标记被切掉时解析会误判）。
func (h *Handler) execFullOutput(key string, hostID int64, snapshot string) string {
	if h.d.ExecLogRepo == nil {
		return snapshot
	}
	full, err := h.d.ExecLogRepo.OutputText(key, hostID)
	if err != nil || full == "" {
		return snapshot
	}
	return full
}

// recordExecLogs 把该主机的执行按块写入 linux_patch_exec_logs（审计页「修复记录」）。
func (h *Handler) recordExecLogs(key string, p execHostPlan, parsed execParsed, includeRestart bool, execErr error) error {
	if h.d.ExecLogRepo == nil {
		return nil
	}
	var rows []model.LinuxPatchExecLog
	if len(parsed.Chunks) == 0 {
		tail := ""
		if execErr != nil {
			tail = truncateRunes(execErr.Error(), 500)
		}
		rows = append(rows, model.LinuxPatchExecLog{
			RunKey: key, HostID: p.HostID, HostName: p.Name, HostIP: p.IP,
			Advisories: strings.Join(p.IDs, ","), AdvisoryCount: len(p.IDs),
			Status: "fail", Tail: tail, IncludeRestart: includeRestart,
			StartedAt: time.Now().Format("2006-01-02 15:04:05"),
		})
	} else {
		for _, ck := range parsed.Chunks {
			status := "ok"
			if !ck.OK {
				status = "fail"
			}
			rows = append(rows, model.LinuxPatchExecLog{
				RunKey: key, HostID: p.HostID, HostName: p.Name, HostIP: p.IP,
				Advisories: strings.Join(ck.IDs, ","), AdvisoryCount: len(ck.IDs),
				Cmd: ck.Cmd, Status: status, RC: ck.RC, Tail: ck.Tail, HistoryID: ck.HistoryID,
				IncludeRestart: includeRestart, StartedAt: ck.StartedAt, DurationMs: ck.DurationMs,
			})
		}
	}
	return h.d.ExecLogRepo.InsertBatch(rows)
}

// ExecLogs GET /api/linuxpatch/exec/logs?page=&page_size=&status=&keyword= ——
// 修复记录（持久审计，审计页「修复记录」页签消费）；列表里的 tail 是末 300 字符预览。
func (h *Handler) ExecLogs(c *gin.Context) {
	page, _ := strconv.Atoi(c.Query("page"))
	size, _ := strconv.Atoi(c.Query("page_size"))
	if page < 1 {
		page = 1
	}
	if size <= 0 {
		size = 20
	}
	if size > 100 {
		size = 100
	}
	list, total, err := h.d.ExecLogRepo.List(model.PatchExecLogFilter{
		Status:   strings.TrimSpace(c.Query("status")),
		Keyword:  strings.TrimSpace(c.Query("keyword")),
		Page:     page,
		PageSize: size,
	})
	if err != nil {
		resp.Fail(c, resp.CodeInternal, err.Error())
		return
	}
	resp.OK(c, gin.H{"list": list, "total": total, "page": page, "page_size": size})
}

// ExecLogDetail GET /api/linuxpatch/exec/log/:id —— 单条修复记录的完整输出（明细弹框用）。
func (h *Handler) ExecLogDetail(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	if id <= 0 {
		resp.Fail(c, resp.CodeBadRequest, "参数错误：缺少记录 id")
		return
	}
	e, err := h.d.ExecLogRepo.GetByID(id)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, err.Error())
		return
	}
	if e == nil {
		resp.Fail(c, resp.CodeNotFound, "记录不存在或已过期")
		return
	}
	resp.OK(c, e)
}
