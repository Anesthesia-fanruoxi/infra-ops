package model

// ContainerScan 一次漏洞扫描的摘要。
//
// 口径说明：扫描对象是 **Registry 里的镜像 tag**（不是运行中的容器），
// 因此一行 = 一个「镜像引用 + 一次扫描」，digest 用来回答「两次扫描扫的是不是同一份内容」
// —— tag 会漂移，只有 digest 能对齐。
//
// 只收语言包（third-party 依赖）漏洞：OS 包漏洞（glibc / openssl / bash）与服务实际暴露面
// 几乎无关，保留它们只会把「真正要修的东西」埋掉。
//
// 字段按 OSV 的口径设计（vuln_id / aliases / fixed），当前由 trivy 填充；
// 后续换成自研的 OSV 匹配时，表结构不需要改。
type ContainerScan struct {
	ID           int64  `json:"id"`
	RegistryID   int64  `json:"registry_id"`
	RegistryName string `json:"registry_name"`
	Image        string `json:"image"` // 完整引用，如 registry.local/lib/nginx:1.25
	Repo         string `json:"repo"`  // 不含 registry 地址的仓库名
	Tag          string `json:"tag"`
	Digest       string `json:"digest"` // 扫描时的镜像 manifest digest（tag 漂移判据）
	Platform     string `json:"platform"`
	OSFamily     string `json:"os_family"`  // debian / ubuntu / alpine / rocky / alma
	OSVersion    string `json:"os_version"` // 12.5 / 22.04 / 3.19
	Status       string `json:"status"`     // running / done / error
	Error        string `json:"error"`
	Ecosystems   string `json:"ecosystems"` // 涉及的生态，逗号分隔（golang,npm,maven…）

	Engine        string `json:"engine"`         // trivy（P1）/ osv（P2 自研）
	EngineVersion string `json:"engine_version"` // trivy 版本
	DBUpdatedAt   string `json:"db_updated_at"`  // 漏洞库更新时间，决定「结论是否过期」

	// AI 分析（翻译 + 修复建议，Markdown 原文）。落库而不是只放前端内存：
	// 结论跟着这份扫描走，重启/换机/隔天再看都还在，导出 Markdown 也有稳定来源。
	AIReport string `json:"ai_report"`
	AIAt     string `json:"ai_at"` // 生成时间：漏洞库会更新，旧结论要能看出按哪天的库生成
	// AIReady 列表页用：报告正文几十 KB，列表不返回 ai_report，只回一个「有没有生成过」。
	// 历史条目据此打标记，进详情才取全文。
	AIReady bool `json:"ai_ready"`

	VulnTotal int `json:"vuln_total"`
	Critical  int `json:"critical"`
	High      int `json:"high"`
	Medium    int `json:"medium"`
	Low       int `json:"low"`
	Unknown   int `json:"unknown"`
	Fixable   int `json:"fixable"` // 有 FixedVersion 的条数（= 可通过升级消除）

	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
	DurationMs int64  `json:"duration_ms"`
	CreatedAt  string `json:"created_at"`
}

// ContainerVuln 一条漏洞记录（镜像 × 包 × 漏洞）。
type ContainerVuln struct {
	ID        int64    `json:"id"`
	ScanID    int64    `json:"scan_id"`
	VulnID    string   `json:"vuln_id"` // CVE-2024-1234 / GHSA-…
	Aliases   []string `json:"aliases,omitempty"`
	PkgName   string   `json:"pkg_name"`
	PkgPath   string   `json:"pkg_path"` // 语言包的可执行/模块路径（trivy 的 PkgPath）
	Installed string   `json:"installed"`
	Fixed     string   `json:"fixed"` // 为空 = 上游还没有修复版本
	Severity  string   `json:"severity"`
	CVSS      float64  `json:"cvss"`
	Title     string   `json:"title"`
	// Description 上游公告原文（英文，落库时截断到 400 字符）。
	// AI 逐条解释「是什么漏洞 / 有什么危害」靠它，光看标题只能猜。
	Description  string `json:"description"`
	URL          string `json:"primary_url"`
	Target       string `json:"target"`       // trivy 的 Target，如 "nginx (debian 12.5)"
	Class        string `json:"class"`        // os-pkgs / lang-pkgs（只入库 lang-pkgs）
	Layer        string `json:"layer"`        // 归属层 digest（P1 为空，P2 自研解包时填充）
	Ecosystem    string `json:"ecosystem"`    // golang / npm / maven / pypi / nuget / rust / php / ruby
	Relationship string `json:"relationship"` // direct / indirect（trivy 对部分生态不给，缺省为空）
}

// ContainerScanDetail 扫描详情：摘要 + 漏洞清单。
type ContainerScanDetail struct {
	Scan  ContainerScan   `json:"scan"`
	Vulns []ContainerVuln `json:"vulns"`
}

// ContainerEngineStatus 扫描引擎（trivy）的可用性与版本信息。
type ContainerEngineStatus struct {
	Ready       bool   `json:"ready"`
	Path        string `json:"path"` // 实际使用的可执行文件路径
	Version     string `json:"version"`
	DBUpdatedAt string `json:"db_updated_at"`
	Error       string `json:"error"` // 未就绪时的原因（前端直接展示）
}

// ContainerEngineInstall 引擎自动下载安装的进度（单例：同一时刻只允许一个安装任务）。
//
// 为什么要进度而不是同步等：安装包约 70MB，走 GitHub 加速代理也要几十秒到几分钟；
// 同步请求在前端只能转圈，用户分不清「在下载」还是「卡死了」。
type ContainerEngineInstall struct {
	Running bool   `json:"running"`
	Phase   string `json:"phase"`   // downloading / extracting / verifying / done / error
	Done    int64  `json:"done"`    // 已下载字节
	Total   int64  `json:"total"`   // 总字节（响应头 Content-Length，可能为 0）
	Message string `json:"message"` // 阶段说明或失败原因
}
