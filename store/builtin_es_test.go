package store

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestElasticsearchTemplateAutoPassword ES 的密码不能在重跑时通过环境变量修改，
// 所以模板不再提供输入项：由平台首次生成、重跑复用、旧数据自动 reset 对齐。
// 这条测试防止有人「顺手加回一个密码输入框」——那只会让使用者以为改得动。
func TestElasticsearchTemplateAutoPassword(t *testing.T) {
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
	for _, v := range vars {
		if v["name"] == "elastic_password" {
			t.Fatal("ES 模板不应再提供密码输入项（重跑时改了也不生效）")
		}
	}

	script, err := loadBuiltinScript(*tpl)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, "{{elastic_password}}") {
		t.Fatal("脚本仍在插值密码变量")
	}
	for _, want := range []string{"openssl rand", "PASS_REUSED", "elasticsearch-reset-password"} {
		if !strings.Contains(script, want) {
			t.Fatalf("缺少自动密码处理的关键逻辑: %s", want)
		}
	}
}
