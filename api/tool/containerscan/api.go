// api.go 容器镜像漏洞扫描的 HTTP 入口。
//
// 对外只有四件事：发起扫描、轮询进度、翻历史与明细、配置扫描引擎。
// 扫描结果是**时点快照**（镜像 digest 决定「扫的是哪一份内容」），所以详情接口不做
// 与最新 tag 的自动对齐 —— 用户要看新结果就再扫一次，两次的 digest 差异自己会说话。
package containerscan

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	"infra-ops/common/resp"
	"infra-ops/model"
)

// scanReq POST /api/containerscan/scan
type scanReq struct {
	RegistryID int64  `json:"registry_id" binding:"required"`
	Repo       string `json:"repo" binding:"required"`
	Tag        string `json:"tag"`
	Platform   string `json:"platform"`
}

// StartScan POST /api/containerscan/scan —— 启动后台扫描，返回任务 key 与落库 id。
func (h *Handler) StartScan(c *gin.Context) {
	var req scanReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	reg, err := h.d.Registries.GetByID(req.RegistryID)
	if err != nil || reg == nil {
		resp.Fail(c, resp.CodeNotFound, "镜像仓库连接不存在")
		return
	}
	// 引擎未就绪时直接拒绝，并把「怎么装」写在 message 里（比让 trivy 报 exec 错误清楚）
	engine := h.EngineStatus()
	if !engine.Ready {
		resp.Fail(c, resp.CodeBadRequest, engine.Error)
		return
	}
	opt, err := h.newScanOptions(reg, req.Repo, req.Tag, req.Platform)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	if opt.Platform == "" {
		opt.Platform = "linux/amd64"
	}

	now := time.Now()
	scan := &model.ContainerScan{
		RegistryID: reg.ID, RegistryName: reg.Name, Image: opt.Image,
		Repo: strings.Trim(strings.TrimSpace(req.Repo), "/"), Tag: strings.TrimSpace(req.Tag),
		Platform: opt.Platform, Engine: "trivy",
		EngineVersion: engine.Version, DBUpdatedAt: engine.DBUpdatedAt,
		StartedAt: now.Format("2006-01-02 15:04:05"),
	}
	if scan.Tag == "" {
		scan.Tag = "latest"
	}
	id, err := h.d.Scans.Create(scan)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, err.Error())
		return
	}

	key := fmt.Sprintf("cscan-%d", now.UnixNano())
	h.mu.Lock()
	h.evictLocked()
	h.tasks[key] = &scanTask{Key: key, ScanID: id, Phase: "running", Message: "已提交，等待引擎启动…", Started: now}
	h.mu.Unlock()

	// 脱离请求生命周期：用户可能切页，扫描本身最长 20 分钟
	go h.runScan(key, id, reg, opt, engine)
	resp.OK(c, gin.H{"key": key, "scan_id": id, "image": opt.Image})
}

// Progress GET /api/containerscan/progress?key=
func (h *Handler) Progress(c *gin.Context) {
	key := strings.TrimSpace(c.Query("key"))
	v := h.progress(key)
	if v == nil {
		resp.OK(c, gin.H{"found": false, "active": false})
		return
	}
	resp.OK(c, gin.H{"found": true, "active": v.Phase == "running", "status": v})
}

// Scans GET /api/containerscan/scans?registry_id=&keyword=&limit= —— 扫描历史。
func (h *Handler) Scans(c *gin.Context) {
	registryID, _ := strconv.ParseInt(strings.TrimSpace(c.Query("registry_id")), 10, 64)
	limit, _ := strconv.ParseInt(strings.TrimSpace(c.Query("limit")), 10, 64)
	items, err := h.d.Scans.List(registryID, c.Query("keyword"), int(limit))
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取扫描历史失败："+err.Error())
		return
	}
	resp.OK(c, gin.H{"list": items})
}

// ScanDetail GET /api/containerscan/scan/:id —— 摘要 + 漏洞明细。
func (h *Handler) ScanDetail(c *gin.Context) {
	id := shared.ParseID(c)
	scan, vulns, err := h.d.Scans.Get(id)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取扫描结果失败："+err.Error())
		return
	}
	if scan == nil {
		resp.Fail(c, resp.CodeNotFound, "扫描记录不存在")
		return
	}
	resp.OK(c, model.ContainerScanDetail{Scan: *scan, Vulns: vulns})
}

// DeleteScan DELETE /api/containerscan/scan/:id
//
// 一次删除三样：扫描摘要、漏洞明细、AI 报告（后者是摘要表里的一列）——
// 报告没有独立文件，不留孤儿。内存里的分析状态一并清掉。
func (h *Handler) DeleteScan(c *gin.Context) {
	id := shared.ParseID(c)
	if err := h.d.Scans.Delete(id); err != nil {
		resp.Fail(c, resp.CodeInternal, "删除扫描记录失败："+err.Error())
		return
	}
	h.aiForget(id)
	resp.OK(c, nil)
}

// Engine GET /api/containerscan/engine —— 引擎可用性与版本。
func (h *Handler) Engine(c *gin.Context) {
	resp.OK(c, h.EngineStatus())
}

// engineReq PUT /api/containerscan/engine {path}（path 为空 = 清除自定义路径，回到自动探测）
type engineReq struct {
	Path string `json:"path"`
}

// SetEngine PUT /api/containerscan/engine
func (h *Handler) SetEngine(c *gin.Context) {
	var req engineReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	p := strings.TrimSpace(req.Path)
	if p != "" && !fileExists(p) {
		resp.Fail(c, resp.CodeBadRequest, "文件不存在："+p)
		return
	}
	if h.d.Settings == nil {
		resp.Fail(c, resp.CodeInternal, "设置存储不可用")
		return
	}
	if err := h.d.Settings.Set("trivy_path", p); err != nil {
		resp.Fail(c, resp.CodeInternal, "保存 trivy 路径失败："+err.Error())
		return
	}
	resp.OK(c, h.EngineStatus())
}

// InstallEngine POST /api/containerscan/engine/install —— 后台下载 trivy 到 data/bin。
// 立即返回进度快照（running=true），前端轮询 GET 同一路径看进度。
func (h *Handler) InstallEngine(c *gin.Context) {
	if _, _, err := trivyAsset(); err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	resp.OK(c, h.BeginInstall())
}

// InstallEngineProgress GET /api/containerscan/engine/install
func (h *Handler) InstallEngineProgress(c *gin.Context) {
	resp.OK(c, h.InstallState())
}
