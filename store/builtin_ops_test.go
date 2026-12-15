package store

import (
	"regexp"
	"strings"
	"testing"
)

// opsTemplates 本批「运维组件」基础模板（XXL-JOB / Apollo / Eureka / Seata）。
// 它们的共同口径：镜像默认 latest（仅参考，允许改）；需要 DB 的复用平台 MySQL 连接（type=mysql）。
var opsTemplates = []string{
	"部署 XXL-JOB 调度中心",
	"部署 Apollo 配置中心（Config + Admin + Portal）",
	"部署 Eureka 注册中心",
	"部署 Seata Server",
}

var placeholderRe = regexp.MustCompile(`\{\{([A-Za-z0-9_]+)\}\}`)
var varNameRe = regexp.MustCompile(`"name":"([A-Za-z0-9_]+)"`)

// imageTagRe 镜像默认值里的显式 tag：latest 或具体版本号（2.5.2 / v3.0.0）。
var imageTagRe = regexp.MustCompile(`:(latest|[0-9]+(\.[0-9]+)*)"`)

// findTemplateByName 按名称取内置模板；找不到直接 Fatal。
func findTemplateByName(t *testing.T, name string) builtinTemplate {
	t.Helper()
	for _, tpl := range builtinTemplates {
		if tpl.name == name {
			return tpl
		}
	}
	t.Fatalf("内置模板不存在: %s", name)
	return builtinTemplate{}
}

// TestOpsTemplatesContract 本批模板的契约：
//  1. 脚本与 SQL 资产都能装载（改路径 / 改 embed 会在这里炸）
//  2. 脚本里的 {{占位符}} 都在 variables 里声明过（与 api/deploy 的校验同口径，编辑期就拦住）
//  3. 镜像默认值带显式 tag（latest 仅作参考可改；Apollo 因表结构随版本走，钉死 2.5.2）
//  4. 依赖 MySQL 的模板都带 type=mysql 变量，方便直接选平台连接
func TestOpsTemplatesContract(t *testing.T) {
	for _, name := range opsTemplates {
		tpl := findTemplateByName(t, name)

		script, err := loadBuiltinScript(tpl)
		if err != nil {
			t.Fatalf("模板 %s 装载失败: %v", name, err)
		}
		if !strings.Contains(script, "docker compose") {
			t.Fatalf("模板 %s 未走 docker compose 部署", name)
		}
		if !strings.Contains(script, "middleware_net") {
			t.Fatalf("模板 %s 未加入 middleware_net 共享网络", name)
		}

		// 占位符必须都有声明（内置 __xxx 由执行引擎注入，免声明）
		declared := map[string]bool{}
		for _, m := range varNameRe.FindAllStringSubmatch(tpl.variables, -1) {
			declared[m[1]] = true
		}
		for _, m := range placeholderRe.FindAllStringSubmatch(script, -1) {
			n := m[1]
			if strings.HasPrefix(n, "__") {
				continue
			}
			if !declared[n] {
				t.Fatalf("模板 %s 的占位符 {{%s}} 未在变量表中声明", name, n)
			}
		}

		// 镜像默认值必须带显式 tag：多数模板用 latest（仅参考，允许改）；
		// Apollo 钉死 2.5.2 —— 建表 SQL 随版本走，latest 一跨大版本就会与内置表结构对不上。
		if !imageTagRe.MatchString(tpl.variables) {
			t.Fatalf("模板 %s 的默认镜像没有显式 tag（如 :latest / :2.5.2）", name)
		}

		// 会连 MySQL 的模板必须提供 type=mysql 的平台连接变量（与 Nacos 模板同法）
		if strings.Contains(script, "MYSQL_PWD") && !strings.Contains(tpl.variables, `"type":"mysql"`) {
			t.Fatalf("模板 %s 脚本会连 MySQL，但变量表缺少 type=mysql 的连接变量", name)
		}
	}
}

// TestOpsSQLAssets 内置 SQL 与官方表结构对得上：缺表 / 缺建库语句会在部署期才炸，这里提前拦。
func TestOpsSQLAssets(t *testing.T) {
	cases := []struct {
		tpl      string
		asset    string
		mustHave []string
	}{
		{"部署 XXL-JOB 调度中心", "builtin/xxljob-schema.sql", []string{"CREATE DATABASE IF NOT EXISTS `xxl_job`", "CREATE TABLE `xxl_job_user`", "USE `xxl_job`;"}},
		{"部署 Apollo 配置中心（Config + Admin + Portal）", "builtin/apollo-configdb.sql", []string{"CREATE DATABASE IF NOT EXISTS ApolloConfigDB", "CREATE TABLE `ServerConfig`", "CREATE TABLE `App`"}},
		{"部署 Apollo 配置中心（Config + Admin + Portal）", "builtin/apollo-portaldb.sql", []string{"CREATE DATABASE IF NOT EXISTS ApolloPortalDB", "CREATE TABLE `ServerConfig`", "CREATE TABLE `Users`", "apollo.portal.meta.servers"}},
		{"部署 Seata Server", "builtin/seata-schema.sql", []string{"CREATE TABLE IF NOT EXISTS `global_table`", "CREATE TABLE IF NOT EXISTS `distributed_lock`"}},
	}
	for _, c := range cases {
		tpl := findTemplateByName(t, c.tpl)
		key := ""
		for k, v := range tpl.assets {
			if v == c.asset {
				key = k
			}
		}
		if key == "" {
			t.Fatalf("模板 %s 未挂载资产 %s", c.tpl, c.asset)
		}
		script, err := loadBuiltinScript(tpl)
		if err != nil {
			t.Fatalf("模板 %s 装载失败: %v", c.tpl, err)
		}
		for _, want := range c.mustHave {
			if !strings.Contains(script, want) {
				t.Fatalf("模板 %s 的脚本里缺 SQL 关键内容: %s", c.tpl, want)
			}
		}
	}
}

// TestOpsScriptBranches 分支模板的取值守卫：seata 的注册中心 / 存储模式枚举必须与脚本校验一致。
func TestOpsScriptBranches(t *testing.T) {
	tpl := findTemplateByName(t, "部署 Seata Server")
	script, err := loadBuiltinScript(tpl)
	if err != nil {
		t.Fatalf("装载失败: %v", err)
	}
	// 分支枚举：注册中心二选一、存储 db/file
	for _, kw := range []string{`case "${REGISTRY_TYPE}" in eureka|nacos)`, `case "${STORE_MODE}" in db|file)`} {
		if !strings.Contains(script, kw) {
			t.Fatalf("seata 脚本缺少分支校验：%s", kw)
		}
	}
	// 注册中心二选一：两个方向都要有地址守卫
	for _, guard := range []string{"选择 Eureka 时必须填写地址", "选择 Nacos 时必须填写地址"} {
		if !strings.Contains(script, guard) {
			t.Fatalf("seata 脚本缺少注册中心地址守卫：%s", guard)
		}
	}
	// Nacos 2.x 走 gRPC：预检里要有 +1000 端口的探测
	if !strings.Contains(script, "NACOS_PORT + 1000") {
		t.Fatal("seata 脚本缺少 Nacos gRPC 端口探测")
	}
}

// TestSeataCreatesHomeBeforeSQL seata 的 db 分支要把官方表结构落到 ${HOME_DIR}/seata-schema.sql，
// 目录必须先创建：新机器上 /data/seata 不存在时，重定向会直接 "No such file or directory" 并 exit 1。
func TestSeataCreatesHomeBeforeSQL(t *testing.T) {
	tpl := findTemplateByName(t, "部署 Seata Server")
	script, err := loadBuiltinScript(tpl)
	if err != nil {
		t.Fatalf("装载失败: %v", err)
	}
	mk := strings.Index(script, `mkdir -p "${HOME_DIR}"`)
	cat := strings.Index(script, `cat > "${HOME_DIR}/seata-schema.sql"`)
	if mk < 0 {
		t.Fatal(`seata 脚本缺少主目录创建：mkdir -p "${HOME_DIR}"`)
	}
	if cat < 0 {
		t.Fatal("seata 脚本未落地 seata-schema.sql")
	}
	if mk > cat {
		t.Fatal("mkdir 必须早于写 seata-schema.sql，否则新机器上目录不存在会失败")
	}
}

// TestSeataLoggingPath seata-server 的 ServerRunner 直接注入 ${logging.file.path}：
// 配置里缺这个键会以 "Could not resolve placeholder 'logging.file.path'" 启动失败；
// 路径还必须与 compose 的容器侧挂载点一致，否则日志留在容器里、宿主机看不到。
func TestSeataLoggingPath(t *testing.T) {
	tpl := findTemplateByName(t, "部署 Seata Server")
	script, err := loadBuiltinScript(tpl)
	if err != nil {
		t.Fatalf("装载失败: %v", err)
	}
	if !strings.Contains(script, "logging:\n  file:\n    path: /root/logs/seata") {
		t.Fatal("application.yml 缺少 logging.file.path，seata 启动会报 Could not resolve placeholder")
	}
	if !strings.Contains(script, "${HOME_DIR}/logs:/root/logs/seata") {
		t.Fatal("compose 未把 /root/logs/seata 挂到宿主机 ${HOME_DIR}/logs，日志会留在容器内")
	}
}

// TestSeataSecuritySecretKey seata-server 2.x 的控制台鉴权（JwtTokenUtils）直接注入
// seata.security.secretKey：生成整份 application.yml 覆盖镜像内置配置后，缺这一段会以
// "Could not resolve placeholder 'seata.security.secretKey'" 启动失败（Tomcat 起完再 cancel refresh）。
// ignore.urls 同时要放行登录接口与静态资源，否则控制台连登录页都过不去。
func TestSeataSecuritySecretKey(t *testing.T) {
	tpl := findTemplateByName(t, "部署 Seata Server")
	script, err := loadBuiltinScript(tpl)
	if err != nil {
		t.Fatalf("装载失败: %v", err)
	}
	if !strings.Contains(script, "\n  security:\n    secretKey: ") {
		t.Fatal("application.yml 缺少 seata.security.secretKey，seata 2.x 启动会报 Could not resolve placeholder")
	}
	if !strings.Contains(script, "/api/v1/auth/login") {
		t.Fatal("security.ignore.urls 未放行 /api/v1/auth/login，控制台登录会被鉴权拦截")
	}
	if !strings.Contains(tpl.variables, `"name":"security_secret_key"`) {
		t.Fatal("变量表缺少 security_secret_key，脚本里的占位符无法替换")
	}
	// 表单默认留空（不把一长串密钥糊在界面上），脚本负责回退到官方默认值
	if !strings.Contains(script, `case "${SECRET_KEY}" in ""|*"{{"*)`) {
		t.Fatal("安全密钥留空时应回退官方默认值，否则 seata 启动会报占位符无法解析")
	}
	if strings.Contains(tpl.variables, `"name":"security_secret_key","label":"安全密钥（留空＝Seata 官方默认值；客户端须一致）","default":"SeataSecretKey`) {
		t.Fatal("安全密钥不应预填一长串默认值，留空由脚本兜底即可")
	}
}

// TestSeataRegistryEndpointNormalize 容器里的 127.0.0.1 是容器自己：宿主机上的 Eureka / Nacos / MySQL
// 必须用宿主机 IP 访问，否则 wait_tcp 预检（跑在宿主机上）能过、容器起来后却注册/连库失败。
// Eureka 还有两个隐藏要求：Seata 把地址原样交给 eureka.serviceUrl.default，必须带协议，
// 且客户端请求 {url}/apps/，缺 /eureka 会 404（同样表现为 registration failed）。
func TestSeataRegistryEndpointNormalize(t *testing.T) {
	tpl := findTemplateByName(t, "部署 Seata Server")
	script, err := loadBuiltinScript(tpl)
	if err != nil {
		t.Fatalf("装载失败: %v", err)
	}
	for _, want := range []string{
		`HOST_IP="{{__ip}}"`,
		`*127.0.0.1*|*localhost*|*0.0.0.0*)`,
		`EUREKA_URL="$(fix_loopback "${EUREKA_URL}" eureka_url)"`,
		`NACOS_ADDR="$(fix_loopback "${NACOS_ADDR}" nacos_addr)"`,
		`MYSQL_HOST="$(fix_loopback "${MYSQL_HOST}" db_host)"`,
		`EUREKA_URL="http://${EUREKA_URL}"`,
		`EUREKA_URL="${EUREKA_URL%/}/eureka/"`,
		"registration failed",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("seata 脚本缺少注册中心地址归一：%s", want)
		}
	}
}

// TestSeataRegistryIp 注册中心里登记的 IP 默认取容器自己的网卡地址（172.x）：同一 bridge 网络里能用，
// 宿主机或别的机器上的客户端「发现得到、连不上」。脚本用 SEATA_IP 把登记地址钉成目标机 IP
// （Seata 的 ContainerHelper 只认这个环境变量），并允许用 registry_ip 参数覆盖（NAT / 多网卡场景）。
func TestSeataRegistryIp(t *testing.T) {
	tpl := findTemplateByName(t, "部署 Seata Server")
	script, err := loadBuiltinScript(tpl)
	if err != nil {
		t.Fatalf("装载失败: %v", err)
	}
	for _, want := range []string{
		`REGISTRY_IP="{{registry_ip}}"`,
		`REGISTRY_IP="{{__ip}}"`,
		`SEATA_IP: "${REGISTRY_IP}"`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("seata 脚本缺少对外注册 IP 处理：%s", want)
		}
	}
	if !strings.Contains(tpl.variables, `"name":"registry_ip"`) {
		t.Fatal("变量表缺少 registry_ip，无法在 NAT/多网卡场景覆盖注册地址")
	}
}
