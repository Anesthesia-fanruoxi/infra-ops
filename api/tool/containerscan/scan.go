// scan.go 扫描任务编排：解析镜像引用 → 调 trivy → 汇总落库 → 内存任务表供前端轮询。
//
// 任务范式与 linuxpatch / hostsec 一致：内存注册表 + 前端轮询，不走 SSE
// （扫描是一次长任务、结果一次性给完，不需要逐事件推送）。任务本身不做取消：
// trivy 有自己的 15 分钟上限，超时由 ctx 收尾；提前中断会留下半截缓存，收益不大。
package containerscan

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"infra-ops/common/crypto"
	"infra-ops/model"
	"infra-ops/store/repo"
	"infra-ops/store/setting"
)

const (
	taskKeepAlive = 30 * time.Minute
	taskMaxItems  = 16
	// 同一镜像保留的扫描次数：够做「这次和上次比」即可，不然每次重建 tag 都堆历史
	keepPerImage = 10
)

// Deps 扫描工具的依赖。
type Deps struct {
	Scans      *repo.ContainerScanRepo
	Registries *repo.RegistryRepo
	CryptoS    *crypto.Service
	Settings   *setting.SettingsRepo
}

// Handler 容器镜像扫描处理器。
type Handler struct {
	d Deps

	mu    sync.Mutex
	tasks map[string]*scanTask

	// aiTasks 按 scan_id 记录 AI 分析的在途状态。
	//
	// 为什么要有这张表：AI 生成被设计成「脱离请求生命周期」——
	// 用户关掉弹框、切换记录、甚至离开页面，生成都必须跑完并落库（需求：关闭不中断）。
	// 于是请求上下文只负责「把增量推给当前还连着的客户端」，真正的状态得自己记一份：
	// 防重复触发、给回访的页面一个「还在分析中」的答案。
	aiMu    sync.Mutex
	aiTasks map[int64]*aiTaskState

	install installJob // 引擎自动安装（单例，同一时刻只允许一个）
}

func NewHandler(d Deps) *Handler {
	return &Handler{
		d:       d,
		tasks:   map[string]*scanTask{},
		aiTasks: map[int64]*aiTaskState{},
	}
}

// aiTaskState 一条扫描记录的 AI 分析状态（只存内存：进程重启即失效，
// 但结论本身已落库，重启后照样能看，只是看不到「进行中」）。
type aiTaskState struct {
	Running bool
	Started time.Time
	Error   string
	// Stopped 被用户手动停止：前端要把它和「生成失败」区分开 ——
	// 停止是用户主动的行为，弹红色错误没有道理。
	Stopped bool
	// Cancel 取消生成（用户点停止）；由 StartAI 在启动生成前登记。
	Cancel context.CancelFunc
}

// aiState 取某条记录的 AI 任务状态（不存在返回 nil）。
func (h *Handler) aiState(scanID int64) *aiTaskState {
	h.aiMu.Lock()
	defer h.aiMu.Unlock()
	return h.aiTasks[scanID]
}

// aiBegin 抢占式启动：已经在跑就返回 false，避免同一条记录被重复生成。
func (h *Handler) aiBegin(scanID int64) bool {
	h.aiMu.Lock()
	defer h.aiMu.Unlock()
	if st, ok := h.aiTasks[scanID]; ok && st.Running {
		return false
	}
	h.aiTasks[scanID] = &aiTaskState{Running: true, Started: time.Now()}
	return true
}

// aiAttachCancel 登记取消函数（生成真正开始前调用）。
func (h *Handler) aiAttachCancel(scanID int64, cancel context.CancelFunc) {
	h.aiMu.Lock()
	defer h.aiMu.Unlock()
	if st, ok := h.aiTasks[scanID]; ok {
		st.Cancel = cancel
	}
}

// aiRequestStop 用户点「停止」：立刻把状态置为非运行并取消生成。
//
// 先改状态再 cancel 是有意的：前端停止后会马上停轮询，若状态还写着 running，
// 它下次进来又会以为「还在生成」。
func (h *Handler) aiRequestStop(scanID int64) bool {
	h.aiMu.Lock()
	defer h.aiMu.Unlock()
	st, ok := h.aiTasks[scanID]
	if !ok || !st.Running {
		return false
	}
	if st.Cancel != nil {
		st.Cancel()
	}
	st.Running = false
	st.Stopped = true
	st.Error = ""
	return true
}

// aiFinish 收尾：running=false，失败原因留给回访页面展示。
func (h *Handler) aiFinish(scanID int64, errMsg string) {
	h.aiMu.Lock()
	defer h.aiMu.Unlock()
	h.aiTasks[scanID] = &aiTaskState{Running: false, Started: time.Now(), Error: errMsg}
}

// aiStopped 生成被用户取消后的收尾（不落库、不算错误）。
func (h *Handler) aiStopped(scanID int64) {
	h.aiMu.Lock()
	defer h.aiMu.Unlock()
	h.aiTasks[scanID] = &aiTaskState{Running: false, Started: time.Now(), Stopped: true}
}

// aiForget 删记录时清掉状态，避免内存里留孤儿。
func (h *Handler) aiForget(scanID int64) {
	h.aiMu.Lock()
	defer h.aiMu.Unlock()
	delete(h.aiTasks, scanID)
}

// scanTask 一次扫描的在途状态。结论落库，这里只留进度与展示字段。
type scanTask struct {
	Key     string
	ScanID  int64
	Phase   string // running / done / error
	Message string
	Started time.Time
}

// taskView 轮询返回的任务视图。
type taskView struct {
	Key       string `json:"key"`
	Phase     string `json:"phase"`
	Message   string `json:"message"`
	ScanID    int64  `json:"scan_id"`
	ElapsedMs int64  `json:"elapsed_ms"`
}

func (h *Handler) setTask(key, phase, msg string) {
	h.mu.Lock()
	if t, ok := h.tasks[key]; ok {
		if phase != "" {
			t.Phase = phase
		}
		t.Message = msg
	}
	h.mu.Unlock()
}

// progress 取任务视图（不存在返回 nil）。
func (h *Handler) progress(key string) *taskView {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.tasks[key]
	if !ok {
		return nil
	}
	return &taskView{
		Key: t.Key, Phase: t.Phase, Message: t.Message,
		ScanID: t.ScanID, ElapsedMs: time.Since(t.Started).Milliseconds(),
	}
}

// evictLocked 清理过期任务并限制总量（照 linuxpatch 口径）。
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

// registryHost 取 registry 的 host[:port]（去掉 scheme 与路径）。
// trivy 的镜像引用不接受 scheme，也不能带 /v2 这类路径前缀。
func registryHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		// 裸 host:port：url.Parse 会把 "host" 当 scheme，故直接截断
		return strings.TrimSuffix(strings.SplitN(raw, "/", 2)[0], "/")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// imageRef 拼 trivy 需要的镜像引用：host/repo:tag。
func imageRef(reg *model.Registry, repoName, tag string) (string, error) {
	host := registryHost(reg.URL)
	if host == "" {
		return "", fmt.Errorf("镜像仓库地址无效：%s", reg.URL)
	}
	repoName = strings.Trim(strings.TrimSpace(repoName), "/")
	if repoName == "" {
		return "", fmt.Errorf("请选择要扫描的镜像")
	}
	tag = strings.TrimSpace(tag)
	if tag == "" {
		tag = "latest"
	}
	return host + "/" + repoName + ":" + tag, nil
}

// summarize 统计各严重级与「可修复」数量。
func summarize(vulns []model.ContainerVuln) (crit, high, med, low, unknown, fixable int) {
	for _, v := range vulns {
		switch v.Severity {
		case "CRITICAL":
			crit++
		case "HIGH":
			high++
		case "MEDIUM":
			med++
		case "LOW":
			low++
		default:
			unknown++
		}
		if v.Fixed != "" {
			fixable++
		}
	}
	return
}

// newScanOptions 由 registry 连接与目标镜像构造扫描参数（顺带解密凭据）。
func (h *Handler) newScanOptions(reg *model.Registry, repoName, tag, platform string) (scanOptions, error) {
	image, err := imageRef(reg, repoName, tag)
	if err != nil {
		return scanOptions{}, err
	}
	opt := scanOptions{Image: image, Platform: platform, Insecure: reg.Insecure}
	if reg.AuthType == "basic" && len(reg.EncryptedSecret) > 0 {
		pw, err := h.d.CryptoS.Decrypt(reg.EncryptedSecret)
		if err != nil {
			return opt, fmt.Errorf("解密镜像仓库密码失败")
		}
		opt.Username = reg.Username
		opt.Password = string(pw)
	}
	return opt, nil
}

// runScan 后台执行一次扫描。开始前已落 running 行，结束后覆盖摘要 + 明细。
func (h *Handler) runScan(key string, scanID int64, reg *model.Registry, opt scanOptions, engine model.ContainerEngineStatus) {
	started := time.Now()
	// 本地库新鲜就直接用：弱网/内网环境下每次扫描都联网更新 = 白等一个 5 分钟超时，
	// 而库本身一天才更新一次，24 小时窗口足够。
	opt.SkipDBUpdate = localDBFresh()
	switch {
	case opt.SkipDBUpdate:
		h.setTask(key, "running", "扫描中：使用本地漏洞库，正在拉取镜像层…")
	case localDBExists():
		h.setTask(key, "running", "扫描中：正在检查漏洞库更新…")
	default:
		h.setTask(key, "running", "首次扫描：正在下载漏洞库（约 130MB，通常 1~2 分钟）…")
	}

	rep, err := h.runTrivy(engine.Path, opt)
	finished := time.Now()
	scan := &model.ContainerScan{
		ID:            scanID,
		Engine:        "trivy",
		EngineVersion: engine.Version,
		DBUpdatedAt:   engine.DBUpdatedAt,
		StartedAt:     started.Format("2006-01-02 15:04:05"),
		FinishedAt:    finished.Format("2006-01-02 15:04:05"),
		DurationMs:    finished.Sub(started).Milliseconds(),
	}
	if err != nil {
		scan.Status = "error"
		scan.Error = err.Error()
		_ = h.d.Scans.Fail(scanID, err.Error(), scan.FinishedAt, scan.DurationMs)
		h.setTask(key, "error", err.Error())
		return
	}

	sum := convertReport(rep)
	scan.Digest, scan.OSFamily, scan.OSVersion = sum.Digest, sum.OSFamily, sum.OSVersion
	scan.Ecosystems = strings.Join(sum.Ecosystems, ",")
	scan.VulnTotal = len(sum.Vulns)
	scan.Critical, scan.High, scan.Medium, scan.Low, scan.Unknown, scan.Fixable = summarize(sum.Vulns)
	if len(sum.Vulns) >= maxVulnsPerScan {
		scan.Error = fmt.Sprintf("结果超过 %d 条，已截断", maxVulnsPerScan)
	}
	scan.Status = "done"

	if err := h.d.Scans.Finish(scan, sum.Vulns); err != nil {
		h.setTask(key, "error", "保存扫描结果失败："+err.Error())
		return
	}
	// 保留策略失败不影响本次结果（只是历史会多堆几行）
	_ = h.d.Scans.PruneKeep(reg.ID, opt.Image, keepPerImage)
	h.setTask(key, "done", fmt.Sprintf("完成：发现 %d 个依赖漏洞（严重 %d / 高危 %d），耗时 %s",
		scan.VulnTotal, scan.Critical, scan.High, formatDuration(scan.DurationMs)))
}
