// Package router 负责路由表与中间件装配，不含业务逻辑。
package router

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/api/ailog"
	"infra-ops/api/credential"
	"infra-ops/api/deploy"
	"infra-ops/api/host"
	"infra-ops/api/orchestration"
	"infra-ops/api/overview"
	settingsapi "infra-ops/api/settings"
	"infra-ops/api/sse"
	"infra-ops/api/stack"
	containerscanapi "infra-ops/api/tool/containerscan"
	docsapi "infra-ops/api/tool/docs"
	esapi "infra-ops/api/tool/es"
	hostsecapi "infra-ops/api/tool/hostsec"
	k8s "infra-ops/api/tool/k8s"
	linuxpatchapi "infra-ops/api/tool/linuxpatch"
	metricsapi "infra-ops/api/tool/metrics"
	mysqlapi "infra-ops/api/tool/mysql"
	nacosapi "infra-ops/api/tool/nacos"
	redisapi "infra-ops/api/tool/redis"
	regapi "infra-ops/api/tool/registry"
	sftpapi "infra-ops/api/tool/sftp"
	"infra-ops/common/crypto"
	"infra-ops/common/eventbus"
	"infra-ops/common/middleware"
	"infra-ops/common/resp"
	"infra-ops/common/sshx"
	"infra-ops/common/version"
	"infra-ops/store/repo"
	"infra-ops/store/setting"
)

// Deps 路由所需依赖。
type Deps struct {
	Settings          *setting.SettingsRepo
	CryptoService     *crypto.Service
	SSHClient         *sshx.Client
	Bus               *eventbus.Bus
	DeployConcurrency int // <=0 表示按主机数自适应
}

// Setup 装配路由并返回 gin.Engine。
func Setup(staticFS fs.FS, deps Deps) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	// 方法不匹配时要落到 NoMethod 而不是被当成「路由不存在」，
	// 否则「GET 写成了 POST」这类调用方笔误会收到 404，看不出是方法写错还是路径写错。
	r.HandleMethodNotAllowed = true
	// 未匹配路由 / 方法不允许：gin 默认返回空 body 的 404/405，
	// 前端拦截器拿不到任何说明，只能显示 axios 造出来的
	// `Request failed with status code 404`，看不出是哪条路径对不上。
	// 这里补上「方法 + 路径 + 排查方向」，让错误自己说清楚自己。
	// （真实踩过：/api/mysql/ai/config 上提为 /api/settings/ai 后前端漏改，
	//   表现就是打开连接页直接报错，但看不出是哪条路径。）
	r.NoRoute(func(c *gin.Context) {
		resp.ErrHTTP(c, http.StatusNotFound, resp.CodeNotFound,
			"接口不存在："+c.Request.Method+" "+c.Request.URL.Path)
	})
	r.NoMethod(func(c *gin.Context) {
		resp.ErrHTTP(c, http.StatusMethodNotAllowed, resp.CodeBadRequest,
			"方法不允许："+c.Request.Method+" "+c.Request.URL.Path)
	})

	// 审计中间件（全局，记录全部写操作及其结果）
	auditRepo := repo.NewAuditRepo(deps.Bus)
	r.Use(middleware.Audit(auditRepo))

	// 公开接口（无需鉴权）
	r.GET("/api/healthz", func(c *gin.Context) {
		resp.OK(c, gin.H{"status": "ok"})
	})
	r.GET("/api/version", func(c *gin.Context) {
		resp.OK(c, gin.H{
			"version":    version.Version,
			"build_time": "",
			"go_version": runtime.Version(),
		})
	})

	// 业务接口（桌面单机模式，无鉴权）
	protected := r.Group("/api")
	k8s.Register(protected.Group("/k8s"), deps.CryptoService, deps.Settings)

	// 凭据管理
	credRepo := repo.NewCredentialRepo()
	credHandler := credential.NewHandler(credRepo, deps.CryptoService, deps.Bus, auditRepo)
	cred := protected.Group("/credentials")
	{
		cred.GET("", credHandler.List)
		cred.GET("/generate-key", credHandler.GenerateKey)
		cred.GET("/:id/secret", credHandler.Reveal)
		cred.POST("", credHandler.Create)
		cred.PUT("/:id", credHandler.Update)
		cred.DELETE("/:id", credHandler.Delete)
	}

	// 主机管理
	hostRepo := repo.NewHostRepo()
	hostHandler := host.NewHandler(host.Deps{
		HostRepo:  hostRepo,
		CredRepo:  credRepo,
		CryptoS:   deps.CryptoService,
		SSHC:      deps.SSHClient,
		Bus:       deps.Bus,
		TplRepo:   repo.NewDeployRepo(),
		StackRepo: repo.NewStackRepo(),
	})
	hosts := protected.Group("/hosts")
	{
		hosts.GET("", hostHandler.List)
		hosts.POST("", hostHandler.Create)
		hosts.POST("/batch", hostHandler.BatchCreate)
		// 标签枚举（下拉多选用）。必须注册在 /:id 之前，避免被参数路由截走
		hosts.GET("/tags", hostHandler.Tags)
		hosts.GET("/:id", hostHandler.Get)
		hosts.PUT("/:id", hostHandler.Update)
		hosts.DELETE("/:id", hostHandler.Delete)
		hosts.POST("/:id/test", hostHandler.Test)
		hosts.POST("/:id/ssh", hostHandler.Terminal)
		hosts.POST("/:id/ssh/control", hostHandler.TerminalControl)
		hosts.GET("/:id/installs", hostHandler.Installs)
		hosts.GET("/:id/clusters", hostHandler.Clusters)
		hosts.GET("/:id/services", overview.NewServiceHandler(hostHandler.TplRepo()).HostList)
	}

	// 服务清单：总览聚合入口
	protected.GET("/services", overview.NewServiceHandler(hostHandler.TplRepo()).List)

	// 部署中心
	mysqlRepo := repo.NewMySQLRepo() // 部署/套件渲染期展开「平台 MySQL 连接」也要用，提前建
	deployRepo := repo.NewDeployRepo()
	deployTplHandler := deploy.NewDeployTemplateHandler(deployRepo)
	tpl := protected.Group("/deploy/templates")
	{
		tpl.GET("", deployTplHandler.List)
		tpl.POST("", deployTplHandler.Create)
		tpl.PUT("/:id", deployTplHandler.Update)
		tpl.DELETE("/:id", deployTplHandler.Delete)
	}
	// 镜像仓库连接：部署 hub 镜像源与「镜像仓库」工具页共用同一个仓储
	regRepo := repo.NewRegistryRepo()
	deployTaskHandler := deploy.NewDeployHandler(deployRepo, hostRepo, credRepo, mysqlRepo,
		deps.Settings, deps.CryptoService, deps.SSHClient, deps.Bus, deps.DeployConcurrency)
	protected.POST("/deploy/run", deployTaskHandler.Run)
	protected.GET("/deploy/tasks", deployTaskHandler.Tasks)
	protected.GET("/deploy/tasks/:id", deployTaskHandler.TaskDetail)
	// 重新运行：读取原任务配置回填向导（只读，不产生新任务）
	protected.GET("/deploy/tasks/:id/rerun", deployTaskHandler.Rerun)

	// 任务编排
	orchRepo := repo.NewOrchestrationRepo()
	orchLogRepo := repo.NewOrchestrationLogRepo()
	orchHandler := orchestration.NewOrchHandler(orchRepo, deployRepo, hostRepo, credRepo,
		mysqlRepo, deps.CryptoService, deps.SSHClient, deps.Bus, orchLogRepo)
	orch := protected.Group("/orchestrations")
	{
		orch.GET("", orchHandler.List)
		orch.POST("", orchHandler.Save)
		orch.GET("/:id", orchHandler.Get)
		orch.PUT("/:id", orchHandler.Save)
		orch.DELETE("/:id", orchHandler.Delete)
		orch.POST("/:id/run", orchHandler.Run)
	}
	protected.GET("/orchestration/runs/:id", orchHandler.RunsDetail)
	// 重跑失败步骤：原地复用同一条运行，已成功的单元由引擎自动跳过
	protected.POST("/orchestration/runs/:id/rerun", orchHandler.Rerun)

	// 套件部署
	stackHandler := stack.NewStackHandler(repo.NewStackRepo(), deployRepo, hostRepo, credRepo,
		mysqlRepo, deps.CryptoService, deps.SSHClient, deps.Bus, deps.DeployConcurrency)
	stacks := protected.Group("/stacks")
	{
		stacks.GET("", stackHandler.List)
		stacks.POST("/preflight", stackHandler.Preflight)
		stacks.POST("/run", stackHandler.Run)
		stacks.GET("/runs", stackHandler.Runs)
		stacks.GET("/runs/:id", stackHandler.RunDetail)
		stacks.GET("/instances", stackHandler.ListInstances)
		stacks.GET("/instances/:id", stackHandler.GetInstance)
		stacks.PATCH("/instances/:id", stackHandler.PatchInstance)
		stacks.DELETE("/instances/:id", stackHandler.DeleteInstance)
		stacks.POST("/instances/:id/scale-out", stackHandler.ScaleOut)
		stacks.POST("/instances/:id/scale-in", stackHandler.ScaleIn)
		stacks.POST("/instances/:id/add-component", stackHandler.AddComponent)
		stacks.POST("/instances/:id/remove-component", stackHandler.RemoveComponent)
		stacks.POST("/instances/:id/uninstall", stackHandler.Uninstall)
		stacks.POST("/instances/:id/reinstall", stackHandler.Reinstall)
		stacks.POST("/instances/:id/verify", stackHandler.VerifyInstance)
		stacks.GET("/instances/:id/runs", stackHandler.InstanceRuns)
		// 角色计划（docs/角色物化设计.md §4.5）
		stacks.POST("/plan/preview", stackHandler.PlanPreview)
		stacks.GET("/instances/:id/plan", stackHandler.GetPlan)
		stacks.POST("/instances/:id/replan", stackHandler.ReplanPlan)
	}

	// 部署资产：套件离线物料（上传 / 服务端代下 / 就绪检查），部署时经 SFTP 分发。
	// 部署模板（基础模板）复用同一份资产库与台账，故额外给 /deploy/assets 一组别名，
	// 让「部署模板向导」不必调用 /stacks 路径；上传接口两边通用。
	assetHandler := stack.NewAssetHandler()
	assets := protected.Group("/stacks/assets")
	{
		assets.GET("", assetHandler.List)
		assets.POST("/check", assetHandler.Check)
		assets.POST("/upload", assetHandler.Upload)
		assets.POST("/fetch", assetHandler.Fetch)
		assets.DELETE("/:id", assetHandler.Delete)
	}
	deployAssets := protected.Group("/deploy/assets")
	{
		deployAssets.POST("/check", assetHandler.Check)
		deployAssets.POST("/fetch", assetHandler.Fetch)
	}

	// 工具-镜像仓库（Docker Registry）
	regHandler := regapi.NewHandler(regRepo, deps.CryptoService)
	reg := protected.Group("/registry")
	{
		reg.GET("", regHandler.List)
		reg.POST("", regHandler.Create)
		reg.PUT("/:id", regHandler.Update)
		reg.DELETE("/:id", regHandler.Delete)
		reg.GET("/:id/ping", regHandler.Ping)
		reg.GET("/:id/catalog", regHandler.Catalog)
		reg.GET("/:id/tags", regHandler.Tags)
		reg.GET("/:id/manifest", regHandler.Manifest)
		reg.DELETE("/:id/repo", regHandler.DeleteRepo)
	}

	// 工具-服务漏洞：扫 Registry 里的镜像 tag（不是运行中的容器），只收语言包依赖。
	// OS 包漏洞（glibc / openssl / bash）不出结论：服务对外只暴露自己的端口，这类漏洞
	// 没有对应攻击面，混进结果只会把「真正该升级的那个库」埋掉。
	// P1 引擎是外挂 trivy，结果按 OSV 口径落库（vuln_id / fixed），便于后续换自研匹配。
	// 任务范式与 linuxpatch 一致：后台跑 + 前端轮询（扫描是长任务，不需要 SSE）
	csHandler := containerscanapi.NewHandler(containerscanapi.Deps{
		Scans:      repo.NewContainerScanRepo(),
		Registries: regRepo,
		CryptoS:    deps.CryptoService,
		Settings:   deps.Settings,
	})
	cs := protected.Group("/containerscan")
	{
		cs.POST("/scan", csHandler.StartScan)
		cs.GET("/progress", csHandler.Progress)
		cs.GET("/scans", csHandler.Scans)
		cs.GET("/scan/:id", csHandler.ScanDetail)
		// AI 解读（翻译 + 逐条修复建议，SSE 流式）与 Markdown 导出
		cs.POST("/scan/:id/ai", csHandler.StartAI)
		// 同一路径的 GET 查「是否还在生成」：关掉弹框再回来时靠它决定要不要等
		cs.GET("/scan/:id/ai", csHandler.AIStatus)
		// 手动停止：真打断模型请求，半截报告不落库
		cs.POST("/scan/:id/ai/stop", csHandler.StopAI)
		cs.GET("/scan/:id/export", csHandler.ExportMarkdown)
		cs.DELETE("/scan/:id", csHandler.DeleteScan)
		cs.GET("/engine", csHandler.Engine)
		cs.PUT("/engine", csHandler.SetEngine)
		// 引擎自动安装：下载 trivy 到 data/bin（POST 发起、GET 轮询进度，同一路径）
		cs.POST("/engine/install", csHandler.InstallEngine)
		cs.GET("/engine/install", csHandler.InstallEngineProgress)
	}

	// 工具-文档速览：docx / xlsx / pdf / md / txt 只读预览（xlsx 支持值级另存），
	// 并支持 AI 阅读分析（SSE 流式，只喂本地文本，不接触远端）。
	// 解析全用标准库，不引第三方文档 SDK；pdf 直接以原始字节流交给 WebView2 内置查看器。
	docsHandler := docsapi.NewHandler(docsapi.Deps{
		Settings: deps.Settings,
		CryptoS:  deps.CryptoService,
	})
	dc := protected.Group("/docs")
	{
		dc.POST("/open", docsHandler.Open)
		dc.GET("/raw", docsHandler.Raw)
		dc.POST("/save", docsHandler.Save)
		dc.POST("/ai", docsHandler.AIStart)
		// 对话：问答 + 按指令改写（改写结果以 md-replace 围栏返回，前端确认后应用）
		dc.POST("/chat", docsHandler.Chat)
		dc.POST("/save-text", docsHandler.SaveText)
		// 草稿：改过的文档才写本地临时副本，重启/刷新后恢复；保存或关闭即删除
		dc.POST("/drafts", docsHandler.SaveDraft)
		dc.GET("/drafts", docsHandler.ListDrafts)
		dc.DELETE("/drafts", docsHandler.DeleteDraft)
		// 改动快照：AI 改写前存一份到 data/knowledge/<session>/，保存成功后清理
		dc.POST("/snapshot", docsHandler.Snapshot)
		dc.GET("/snapshots", docsHandler.Snapshots)
		dc.GET("/snapshot", docsHandler.SnapshotContent)
		dc.DELETE("/snapshots", docsHandler.DropSnapshots)
	}

	// 工具-Elasticsearch 连接与浏览
	esRepo := repo.NewESRepo()
	esViewRepo := repo.NewESViewRepo()
	esHandler := esapi.NewHandler(esRepo, deps.CryptoService).WithViewRepo(esViewRepo).
		WithAI(deps.Settings, repo.NewAILogRepo()).
		WithFieldCache(repo.NewESFieldRepo())
	es := protected.Group("/es")
	{
		es.GET("", esHandler.List)
		es.POST("", esHandler.Create)
		es.PUT("/:id", esHandler.Update)
		es.DELETE("/:id", esHandler.Delete)
		es.GET("/:id/ping", esHandler.Ping)
		es.GET("/:id/overview", esHandler.Overview)
		es.GET("/:id/nodes", esHandler.Nodes)
		es.GET("/:id/indices", esHandler.Indices)
		// 索引页总数走独立请求：列表先渲染，总数位异步转圈等它回来
		es.GET("/:id/indices/total", esHandler.IndicesTotal)
		es.GET("/:id/indices/:index/mapping", esHandler.IndexMapping)
		es.POST("/:id/index", esHandler.CreateIndex)
		es.DELETE("/:id/index/:index", esHandler.DeleteIndex)
		// 检索（语义已变更：view_id + kql，内存分页；§14.4/§14.5）
		es.POST("/:id/search", esHandler.SearchKQL)
		es.POST("/:id/search/page", esHandler.SearchPage)
		es.POST("/:id/kql/validate", esHandler.ValidateKQL)
		// 数据视图
		es.POST("/:id/index-pattern/probe", esHandler.Probe)
		es.GET("/:id/views", esHandler.ListViews)
		es.POST("/:id/views", esHandler.CreateView)
		es.GET("/:id/views/:vid", esHandler.GetView)
		es.PUT("/:id/views/:vid", esHandler.UpdateView)
		es.DELETE("/:id/views/:vid", esHandler.DeleteView)
		es.POST("/:id/views/:vid/refresh", esHandler.RefreshView)
		// 分析（去重计数 / 图状）
		es.POST("/:id/analyze/distinct", esHandler.AnalyzeDistinct)
		es.POST("/:id/analyze/chart", esHandler.AnalyzeChart)
		// 生命周期（W1–W4）
		es.GET("/:id/ilm/policies", esHandler.ListILMPolicies)
		es.GET("/:id/ilm/policies/:name", esHandler.GetILMPolicy)
		es.PUT("/:id/ilm/policies/:name", esHandler.PutILMPolicy)
		es.DELETE("/:id/ilm/policies/:name", esHandler.DeleteILMPolicy)
		es.GET("/:id/ilm/explain", esHandler.ExplainILM)
		es.POST("/:id/ilm/retry", esHandler.RetryILM)
		es.GET("/:id/data-streams", esHandler.ListDataStreams)
		es.PUT("/:id/data-streams/:name/lifecycle", esHandler.PutDataStreamLifecycle)
		// 索引模板 / 组件模板（W5–W8 + 模拟）
		es.GET("/:id/index-templates", esHandler.ListIndexTemplates)
		es.GET("/:id/index-templates/:name", esHandler.GetIndexTemplate)
		es.PUT("/:id/index-templates/:name", esHandler.PutIndexTemplate)
		es.DELETE("/:id/index-templates/:name", esHandler.DeleteIndexTemplate)
		es.POST("/:id/index-templates/_simulate", esHandler.SimulateIndexTemplate)
		es.GET("/:id/component-templates", esHandler.ListComponentTemplates)
		es.PUT("/:id/component-templates/:name", esHandler.PutComponentTemplate)
		es.DELETE("/:id/component-templates/:name", esHandler.DeleteComponentTemplate)
		// Grok 解析（本地引擎，不依赖集群；AI 走平台统一接入）
		es.POST("/:id/grok/parse", esHandler.GrokParse)
		es.POST("/:id/grok/ai", esHandler.GrokAI)
		// 按已调通的 pattern 生成可直接粘贴的 Logstash filter（骨架本地拼装，mutate 可 AI 增强）
		es.POST("/:id/grok/logstash", esHandler.GrokLogstash)
		// 系统自带字段缓存：决定生成配置时 remove_field 删哪些（后台探测 + 人工补充）
		es.GET("/:id/default-fields", esHandler.FieldCacheGet)
		es.PUT("/:id/default-fields", esHandler.FieldCachePutExtra)
		es.POST("/:id/default-fields/refresh", esHandler.FieldCacheRefresh)
		// 数据导入（仅桌面端）：预览 → 两阶段导入 → 进度轮询 / 取消。
		// 文件走原生对话框取本地路径、Go 侧流式读；进度照 mysql 的口径用
		// 「注册表 + 轮询」而不是 SSE（要的是「一次请求一个流」的按需进度）。
		es.POST("/:id/import/preview", esHandler.ImportPreview)
		es.GET("/:id/import/exists", esHandler.ImportExists)
		// 导入后核实：目标索引当前文档数（前端每 5 秒刷新一次、最长 1 分钟，确认全部写入）
		es.GET("/:id/import/count", esHandler.ImportCount)
		// 导入分析：手动触发的一条 SSE 流水线（识别文件类型 → 抽样 → AI 生成 pattern），
		// 旁白与生成过程都摊在一条可读的日志流里
		es.POST("/:id/import/analyze", esHandler.ImportAnalyze)
		es.POST("/:id/import", esHandler.Import)
		es.GET("/:id/import/progress", esHandler.ImportProgress)
		es.POST("/:id/import/cancel", esHandler.ImportCancel)
		// 跳过超阈值时的暂停决策：continue 继续导入 / abort 中止（转重新生成 + 删除重建）
		es.POST("/:id/import/resume", esHandler.ImportResume)
	}

	// 工具-SFTP 连接、浏览与文件传输
	sftpRepo := repo.NewSFTPRepo()
	sftpHandler := sftpapi.NewHandler(sftpRepo, deps.CryptoService)
	sftp := protected.Group("/sftp")
	{
		sftp.GET("", sftpHandler.List)
		sftp.POST("", sftpHandler.Create)
		sftp.PUT("/:id", sftpHandler.Update)
		sftp.DELETE("/:id", sftpHandler.Delete)
		sftp.GET("/:id/ping", sftpHandler.Ping)
		sftp.GET("/:id/browse", sftpHandler.Browse)
		sftp.POST("/:id/mkdir", sftpHandler.Mkdir)
		sftp.POST("/:id/upload", sftpHandler.Upload)
		sftp.GET("/:id/download", sftpHandler.Download)
		sftp.DELETE("/:id/delete", sftpHandler.Remove)
		sftp.POST("/:id/rename", sftpHandler.Rename)
	}

	// 工具-MySQL 连接、库表浏览与 SQL 执行
	mysqlHandler := mysqlapi.NewHandler(mysqlapi.Deps{
		Repo:      mysqlRepo,
		AIRepo:    repo.NewMySQLAIRepo(),
		LogRepo:   repo.NewMySQLLogRepo(),
		AILogRepo: repo.NewAILogRepo(),
		HostRepo:  hostRepo,
		CredRepo:  credRepo,
		CryptoS:   deps.CryptoService,
		SSHC:      deps.SSHClient,
		Settings:  deps.Settings,
	})
	my := protected.Group("/mysql")
	{
		my.GET("", mysqlHandler.List)
		my.POST("", mysqlHandler.Create)
		my.PUT("/:id", mysqlHandler.Update)
		my.DELETE("/:id", mysqlHandler.Delete)
		my.GET("/:id/ping", mysqlHandler.Ping)
		my.GET("/:id/databases", mysqlHandler.Databases)
		my.GET("/:id/tables", mysqlHandler.Tables)
		my.GET("/:id/columns", mysqlHandler.Columns)
		my.GET("/:id/table", mysqlHandler.TableDetail)
		my.GET("/:id/mode", mysqlHandler.GetMode)
		my.PUT("/:id/mode", mysqlHandler.SetMode)
		my.POST("/:id/query", mysqlHandler.Query)
		my.POST("/:id/query/cancel", mysqlHandler.CancelQuery)
		my.POST("/:id/query/analyze", mysqlHandler.AnalyzeExplain)
		// AI：接入配置（全局）+ 语义目录 + 自然语言生成 SQL
		// AI 接入配置已上提为平台设置（/api/settings/ai），工具内不再自带配置读写接口
		my.GET("/:id/ai/catalog", mysqlHandler.GetCatalog)
		my.POST("/:id/ai/catalog", mysqlHandler.BuildCatalog)
		// 批量生成目录走后台任务：启动后即可关弹框 / 切页，任务照跑；进度 / 停止另走 task 接口
		my.POST("/:id/ai/catalog/task", mysqlHandler.StartCatalogTask)
		my.GET("/:id/ai/catalog/task", mysqlHandler.GetCatalogTask)
		my.POST("/:id/ai/catalog/task/stop", mysqlHandler.StopCatalogTask)
		my.POST("/:id/ai/sql", mysqlHandler.GenerateSQL)
		// 使用记录：SQL 执行记录（人在工具里执行的语句）；AI 调用记录走统一入口 /api/ai/logs
		my.GET("/sql-logs", mysqlHandler.GetSQLLogs)
		my.DELETE("/sql-logs", mysqlHandler.ClearSQLLogs)
		// 导入导出：边查边写 / 边读边执行，走本地文件（大文件不经 webview 缓冲）
		my.POST("/:id/export", mysqlHandler.Export)
		my.POST("/:id/import", mysqlHandler.Import)
		my.GET("/:id/transfer/progress", mysqlHandler.TransferProgress)
	}

	// 工具-Nacos：连接、命名空间、配置查看 / 发布 / 删除（写操作由审计中间件留痕）
	nacosHandler := nacosapi.NewHandler(repo.NewNacosRepo(), deps.CryptoService, auditRepo)
	nc := protected.Group("/nacos")
	{
		nc.GET("", nacosHandler.List)
		nc.POST("", nacosHandler.Create)
		nc.PUT("/:id", nacosHandler.Update)
		nc.DELETE("/:id", nacosHandler.Delete)
		nc.GET("/:id/detail", nacosHandler.Detail)
		nc.GET("/:id/ping", nacosHandler.Ping)
		nc.GET("/:id/namespaces", nacosHandler.Namespaces)
		nc.GET("/:id/configs", nacosHandler.Configs)
		nc.GET("/:id/config", nacosHandler.ConfigDetail)
		nc.POST("/:id/config", nacosHandler.PublishConfig)
		// 合并命名空间：工具侧的虚拟命名空间（Nacos 里不存在），成员是若干真实命名空间
		nc.GET("/:id/merged-ns", nacosHandler.MergedNSList)
		nc.POST("/:id/merged-ns", nacosHandler.MergedNSCreate)
		nc.PUT("/:id/merged-ns/:mid", nacosHandler.MergedNSUpdate)
		nc.DELETE("/:id/merged-ns/:mid", nacosHandler.MergedNSRemove)
		nc.GET("/:id/merged-ns/:mid/candidates", nacosHandler.MergedNSCandidates)
		nc.POST("/:id/merged-ns/:mid/items", nacosHandler.MergedNSImport)
		nc.GET("/:id/merged-ns/:mid/configs", nacosHandler.MergedNSConfigs)
		nc.GET("/:id/merged-ns/:mid/config", nacosHandler.MergedNSDetail)
		nc.POST("/:id/merged-ns/:mid/config", nacosHandler.MergedNSPublish)
	}

	// 统一 AI 调用记录：各工具写进一张 ai_logs（menu 存页面 id），查询 / 清空按 menu + conn_id 过滤
	aiLogHandler := ailog.NewHandler(repo.NewAILogRepo(), deps.Settings)
	protected.GET("/ai/logs", aiLogHandler.List)
	protected.DELETE("/ai/logs", aiLogHandler.Clear)

	// 工具-Redis 连接、key 浏览与值预览（只读工具，无写入门禁）
	redisHandler := redisapi.NewHandler(redisapi.Deps{
		Repo:     repo.NewRedisRepo(),
		HostRepo: hostRepo,
		CredRepo: credRepo,
		CryptoS:  deps.CryptoService,
		SSHC:     deps.SSHClient,
	})
	rd := protected.Group("/redis")
	{
		rd.GET("", redisHandler.List)
		rd.POST("", redisHandler.Create)
		rd.PUT("/:id", redisHandler.Update)
		rd.DELETE("/:id", redisHandler.Delete)
		rd.GET("/:id/ping", redisHandler.Ping)
		rd.GET("/:id/databases", redisHandler.Databases)
		// key 浏览：结尾模糊匹配 + 游标会话（首次 / 更多 / 全部共用一个接口）
		rd.POST("/:id/keys", redisHandler.Keys)
		rd.GET("/:id/key", redisHandler.Key)
	}

	// 工具-漏洞修复（RHEL 系）：后台扫描任务 + 轮询进度 + 计划表（照 mysql 导入进度的口径，不走 SSE）；
	// v2 增加按公告粒度的远程执行（需重启的公告默认拦截，见 api/tool/linuxpatch/exec.go）
	linuxpatchHandler := linuxpatchapi.NewHandler(linuxpatchapi.Deps{
		HostRepo:    hostRepo,
		CredRepo:    credRepo,
		CryptoS:     deps.CryptoService,
		SSHC:        deps.SSHClient,
		ExecLogRepo: repo.NewPatchExecLogRepo(),
	})
	lp := protected.Group("/linuxpatch")
	{
		lp.POST("/scan", linuxpatchHandler.StartScan)
		lp.GET("/progress", linuxpatchHandler.ScanProgress)
		lp.GET("/plan", linuxpatchHandler.ScanPlan)
		lp.POST("/execute", linuxpatchHandler.StartExec)
		lp.GET("/execute/progress", linuxpatchHandler.ExecProgress)
		lp.GET("/execute/result", linuxpatchHandler.ExecResult)
		lp.GET("/exec/logs", linuxpatchHandler.ExecLogs)
		lp.GET("/exec/log/:id", linuxpatchHandler.ExecLogDetail)
	}

	// 工具-主机安全审计（v1 仅 Rocky）：SSH 只读采集（脚本内置不可传参）→ 规则判定 →
	// 报告留痕；AI 解读单独走 SSE（只分析拉回本地的文本，永不接触主机）
	hostsecHandler := hostsecapi.NewHandler(hostsecapi.Deps{
		HostRepo: hostRepo,
		CredRepo: credRepo,
		CryptoS:  deps.CryptoService,
		SSHC:     deps.SSHClient,
		Settings: deps.Settings,
		Reports:  repo.NewHostsecReportRepo(),
	})
	hs := protected.Group("/hostsec")
	{
		hs.POST("/scan", hostsecHandler.StartScan)
		hs.GET("/progress", hostsecHandler.ScanProgress)
		hs.GET("/report", hostsecHandler.ScanReport)
		hs.GET("/reports", hostsecHandler.ReportList)
		// 列表页进入时一次拉回所有主机的最近采集摘要（避免逐台往返）
		hs.GET("/latest", hostsecHandler.Latest)
		hs.GET("/autostart", hostsecHandler.Autostart)
		hs.GET("/report/detail", hostsecHandler.ReportDetail)
		hs.POST("/ai", hostsecHandler.StartAI)
		// 多主机融合分析：把同一批主机的报告合成一份集群视角报告（SSE）
		hs.POST("/fusion", hostsecHandler.Fusion)
		hs.GET("/fusions", hostsecHandler.ListFusions)
		hs.GET("/fusions/:id", hostsecHandler.GetFusion)
		hs.DELETE("/fusions/:id", hostsecHandler.DeleteFusion)
	}

	// 工具-监控查询：Prometheus / VictoriaMetrics 查询（AI 生成 PromQL / 解读结果）
	metricsHandler := metricsapi.NewHandler(repo.NewMetricsRepo(), deps.CryptoService, deps.Settings, repo.NewAILogRepo())
	mt := protected.Group("/metrics")
	{
		mt.GET("/conns", metricsHandler.List)
		mt.POST("/conns", metricsHandler.Create)
		mt.PUT("/conns/:id", metricsHandler.Update)
		mt.DELETE("/conns/:id", metricsHandler.Delete)
		mt.POST("/conns/:id/ping", metricsHandler.Ping)
		mt.GET("/conns/:id/metric-names", metricsHandler.MetricNames)
		mt.POST("/conns/:id/query", metricsHandler.Query)
		mt.POST("/conns/:id/ai/promql", metricsHandler.GeneratePromQL)
		mt.POST("/conns/:id/ai/explain", metricsHandler.ExplainResult)
	}

	// 平台设置：AI 接入与系统信息（设置页唯一的入口，任何功能要调模型都走这套配置）
	settingsHandler := settingsapi.NewHandler(settingsapi.Deps{
		Settings: deps.Settings,
		CryptoS:  deps.CryptoService,
	})
	st := protected.Group("/settings")
	{
		st.GET("/ai", settingsHandler.GetAI)
		st.PUT("/ai", settingsHandler.SaveAI)
		st.POST("/ai/test", settingsHandler.TestAI)
		st.POST("/ai/models", settingsHandler.ListAIModels)
		st.GET("/system", settingsHandler.GetSystem)
		st.GET("/deploy", settingsHandler.GetDeploy)
		st.PUT("/deploy", settingsHandler.PutDeploy)
		st.GET("/automation", settingsHandler.GetAutomation)
		st.PUT("/automation", settingsHandler.PutAutomation)
		// 备份恢复：导出（加密落盘）/ 恢复前预览 / 恢复（暂存，重启换入）
		st.POST("/backup/export", settingsHandler.BackupExport)
		st.POST("/backup/preview", settingsHandler.BackupPreview)
		st.POST("/backup/restore", settingsHandler.BackupRestore)
	}

	// 总览 & 审计日志（审计日志统一走 /api/sse/audits 单一查询流）
	miscHandler := overview.NewHandler(hostRepo, auditRepo)
	protected.GET("/overview", miscHandler.Overview)

	// SSE 推送
	sseHandler := sse.NewHandler(deps.Bus, hostRepo, credRepo, auditRepo)
	protected.GET("/sse/overview", sseHandler.Overview)
	protected.GET("/sse/hosts", sseHandler.HostStatus)
	protected.GET("/sse/audits", sseHandler.Audits)
	protected.GET("/sse/deploy", deployTaskHandler.SSEProgress)
	protected.GET("/sse/deploy/setup", deployTaskHandler.SSESetup)
	protected.GET("/sse/deploy/log", deployTaskHandler.SSELog)
	protected.GET("/sse/orchestration/steps", orchHandler.SSESteps)
	protected.GET("/sse/orchestration/detail", orchHandler.SSEDetail)
	protected.GET("/sse/stacks/setup", stackHandler.SSESetup)
	protected.GET("/sse/stacks/log", stackHandler.SSELog)

	// 前端静态资源
	if staticFS != nil {
		// 启动时读取 index.html，并注入实例启动时间标记（控制台可见，便于确认浏览器加载的是新构建）
		rawHTML, _ := fs.ReadFile(staticFS, "index.html")
		startStamp := time.Now().Format("2006-01-02 15:04:05")
		indexHTML := strings.ReplaceAll(string(rawHTML), "</head>",
			`<script>console.info("[infra-ops] 实例启动于 `+startStamp+` —— 若看不到此行说明前端未更新")</script></head>`)
		r.GET("/", func(c *gin.Context) {
			// 不加缓存：index.html 引用带内容哈希 ETag 的静态资源，升级后必须重新拉取
			c.Header("Cache-Control", "no-store")
			c.Data(200, "text/html; charset=utf-8", []byte(indexHTML))
		})
		// embed FS 中文件在 static/... 下，需要取子目录
		staticSub, err := fs.Sub(staticFS, "static")
		if err == nil {
			// 嵌入文件修改时间为固定值，http.FileServer 会稳定返回 304 使浏览器沿用旧 JS。
			// 改为基于内容哈希的 ETag + no-store：内容变化即强制重新下载，避免新旧 JS 混用。
			staticServer := http.StripPrefix("/static", &embedFileServer{fs: staticSub})
			r.GET("/static/*filepath", func(c *gin.Context) {
				staticServer.ServeHTTP(c.Writer, c.Request)
			})
		}
	}

	return r
}

// embedFileServer 用内容哈希 ETag 提供嵌入静态文件，避免嵌入文件固定修改时间导致的 304 陈旧缓存。
type embedFileServer struct{ fs fs.FS }

func (s *embedFileServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	upath := strings.TrimPrefix(r.URL.Path, "/")
	f, err := s.fs.Open(upath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	data, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "read static file failed", http.StatusInternalServerError)
		return
	}
	sum := sha256.Sum256(data)
	etag := fmt.Sprintf("\"%x\"", sum[:16])
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	http.ServeContent(w, r, fi.Name(), time.Time{}, bytesReader(data))
}

// bytesReader 避免额外依赖：io.NopCloser 包装供 ServeContent 使用。
func bytesReader(b []byte) io.ReadSeeker {
	return &bytesReaderT{b: b}
}

type bytesReaderT struct {
	b   []byte
	off int
}

func (r *bytesReaderT) Read(p []byte) (int, error) {
	if r.off >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.off:])
	r.off += n
	return n, nil
}

func (r *bytesReaderT) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		r.off = int(offset)
	case io.SeekCurrent:
		r.off += int(offset)
	case io.SeekEnd:
		r.off = len(r.b) + int(offset)
	}
	if r.off < 0 {
		r.off = 0
	}
	return int64(r.off), nil
}
