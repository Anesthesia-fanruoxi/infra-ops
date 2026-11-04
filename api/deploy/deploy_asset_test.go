package deploy

import (
	"testing"

	"infra-ops/model"
)

// TestTemplateAssetNeeds 模板声明的资产解析：缺字段的条目要跳过，而不是让整台主机失败。
func TestTemplateAssetNeeds(t *testing.T) {
	tpl := &model.DeployTemplate{Assets: []byte(`[
		{"key":"rabbitmq_delayed_message_exchange","version":"3.11.1","file_name":"rabbitmq_delayed_message_exchange-3.11.1.ez","remote_dir":"{{home_dir}}/plugins"},
		{"key":"","version":"1","file_name":"x"},
		{"key":"k","version":"","file_name":"x"},
		{"key":"k","version":"1","file_name":""}
	]`)}
	got := TemplateAssetNeeds(tpl)
	if len(got) != 1 || got[0].Version != "3.11.1" {
		t.Fatalf("应只保留完整声明: %+v", got)
	}
	if TemplateAssetNeeds(nil) != nil || TemplateAssetNeeds(&model.DeployTemplate{}) != nil {
		t.Fatal("空声明应返回 nil")
	}
	if TemplateAssetNeeds(&model.DeployTemplate{Assets: []byte("not-json")}) != nil {
		t.Fatal("非法 JSON 应视为无资产，不能阻断部署")
	}
}

// TestRenderAssetDir 目标目录只渲染 {{home_dir}}：取主机参数，缺失回落 /data。
func TestRenderAssetDir(t *testing.T) {
	if got := RenderAssetDir("{{home_dir}}/plugins", map[string]string{"home_dir": "/data/rabbitmq"}); got != "/data/rabbitmq/plugins" {
		t.Fatalf("渲染结果: %q", got)
	}
	if got := RenderAssetDir("{{home_dir}}/plugins", nil); got != "/data/plugins" {
		t.Fatalf("缺 home_dir 应回落 /data: %q", got)
	}
	if got := RenderAssetDir("/opt/plugins", nil); got != "/opt/plugins" {
		t.Fatalf("无占位目录应原样返回: %q", got)
	}
}
