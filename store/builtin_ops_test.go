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
	"部署 Apollo 配置中心（Config + Admin）",
	"部署 Eureka 注册中心",
	"部署 Seata Server",
}

var placeholderRe = regexp.MustCompile(`\{\{([A-Za-z0-9_]+)\}\}`)
var varNameRe = regexp.MustCompile(`"name":"([A-Za-z0-9_]+)"`)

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
//  3. 镜像默认 latest（本批口径：镜像只是参考，允许改）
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

		// 镜像默认 latest（用户口径：默认镜像只是参考，允许改）
		if !strings.Contains(tpl.variables, `:latest"`) {
			t.Fatalf("模板 %s 的默认镜像不是 latest", name)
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
		{"部署 Apollo 配置中心（Config + Admin）", "builtin/apollo-configdb.sql", []string{"CREATE DATABASE IF NOT EXISTS ApolloConfigDB", "CREATE TABLE `ServerConfig`", "CREATE TABLE `App`"}},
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
