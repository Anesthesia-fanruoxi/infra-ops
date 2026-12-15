package store

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestElasticsearchTemplatePasswordContract ES 的密码「填了就生效、不填就自动生成」这条契约
// 靠三处协同，任何一处被改掉都会让使用者以为密码改得动、实际没改：
//  1. 模板声明 elastic_password（可留空，掩码输入）；
//  2. 脚本首选用它、留空沿用 secrets.env、都没有才随机生成；
//  3. 已有数据且密码不一致时用 _security API 真正改密，而不是只改环境变量。
func TestElasticsearchTemplatePasswordContract(t *testing.T) {
	var tpl *builtinTemplate
	for i := range builtinTemplates {
		if builtinTemplates[i].name == "部署 Elasticsearch" {
			tpl = &builtinTemplates[i]
			break
		}
	}
	if tpl == nil {
		t.Fatal("缺少内置模板「部署 Elasticsearch」")
	}

	var vars []map[string]interface{}
	if err := json.Unmarshal([]byte(tpl.variables), &vars); err != nil {
		t.Fatalf("变量声明不是合法 JSON: %v", err)
	}
	var passVar map[string]interface{}
	for _, v := range vars {
		if v["name"] == "elastic_password" {
			passVar = v
			break
		}
	}
	if passVar == nil {
		t.Fatal("ES 模板应提供 elastic_password 输入项（留空自动生成）")
	}
	if passVar["type"] != "password" {
		t.Fatalf("elastic_password 应为 type=password（前端掩码输入），实际 %v", passVar["type"])
	}
	if passVar["required"] == true {
		t.Fatal("elastic_password 不应必填：留空表示由平台自动生成")
	}

	script, err := loadBuiltinScript(*tpl)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "{{elastic_password}}") {
		t.Fatal("脚本未消费 elastic_password 变量")
	}
	for _, want := range []string{
		"gen_password",                                // 留空时随机生成
		"OLD_PASS",                                    // 未填写时沿用 secrets.env 中的既有密码
		"_security/user/elastic/_password",            // 已有数据时真正改密
		"elasticsearch-reset-password",                // 旧数据没有密码记录时的兜底重置
		"xpack.security.enabled=true",                 // 认证必须是开启的
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("缺少密码处理的关键逻辑: %s", want)
		}
	}
}

// TestElasticsearchDowngradeGuard ES 9.x 在数据目录写的是 nodes「标记文件」（声明最低兼容 8.0），
// 7.x/8.x 读到它直接拒绝启动：
//   data path [...] is not compatible with Elasticsearch v7.17.6
// 内置模板与 ES 集群套件脚本挂的是同一个数据目录，两处都要在起容器之前拦住，
// 否则用户只能看到一屏 Java 堆栈、还以为换版本就能解决。
func TestElasticsearchDowngradeGuard(t *testing.T) {
	var tpl *builtinTemplate
	for i := range builtinTemplates {
		if builtinTemplates[i].name == "部署 Elasticsearch" {
			tpl = &builtinTemplates[i]
			break
		}
	}
	if tpl == nil {
		t.Fatal("缺少内置模板「部署 Elasticsearch」")
	}
	script, err := loadBuiltinScript(*tpl)
	if err != nil {
		t.Fatalf("装载失败: %v", err)
	}
	const guard = `if [ -f "${DATA_DIR}/nodes" ]`
	if !strings.Contains(script, guard) {
		t.Fatal("内置模板缺少 9.x 数据目录降级预检，7.x/8.x 启动只会抛 Java 堆栈")
	}
	if strings.Index(script, guard) > strings.Index(script, "docker compose -f") {
		t.Fatal("降级预检必须在 docker compose up 之前")
	}

	node, err := StackFS.ReadFile("stacks/elasticsearch/scripts/node.sh")
	if err != nil {
		t.Fatalf("读取集群节点脚本失败: %v", err)
	}
	ns := string(node)
	const nodeGuard = `if [ -f "${HOME_DIR}/data/nodes" ]`
	if !strings.Contains(ns, nodeGuard) {
		t.Fatal("ES 集群节点脚本缺少 9.x 数据目录降级预检")
	}
	if strings.Index(ns, nodeGuard) > strings.Index(ns, "docker compose -f") {
		t.Fatal("集群节点的降级预检必须在 docker compose up 之前")
	}
}
