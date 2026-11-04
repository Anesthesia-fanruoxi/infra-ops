package store

import (
	"encoding/json"
	"strings"
	"testing"

	"infra-ops/model"
)

// TestBuiltinTemplateAssets 内置模板的离线资产声明必须可解析、字段完整。
// 这类 JSON 是种子数据（编译期字符串），写错不会在编译期报错，只会在部署那天变成「静默不走本地」。
func TestBuiltinTemplateAssets(t *testing.T) {
	for _, tpl := range builtinTemplates {
		if strings.TrimSpace(tpl.needAssets) == "" {
			continue
		}
		var needs []model.StackAssetNeed
		if err := json.Unmarshal([]byte(tpl.needAssets), &needs); err != nil {
			t.Fatalf("模板 %s 的 assets 不是合法 JSON: %v", tpl.name, err)
		}
		if len(needs) == 0 {
			t.Fatalf("模板 %s 声明了空 assets", tpl.name)
		}
		for _, n := range needs {
			if n.Key == "" || n.Version == "" || n.FileName == "" || n.RemoteDir == "" {
				t.Fatalf("模板 %s 的资产声明缺字段: %+v", tpl.name, n)
			}
			if len(n.FetchURLs) == 0 {
				t.Fatalf("模板 %s 的资产 %s 没有下载地址，缺失时无法兜底", tpl.name, n.FileName)
			}
		}
	}
}

// TestRabbitMQTemplateAssetMatchesScript 基础模板 RabbitMQ 的资产版本必须与脚本推导矩阵一致。
// 不一致的后果：平台把 3.11.1 分发到 plugins，脚本按别的版本找文件、找不到又去下载，
// 「优先走本地」失效且多耗一次外网。
func TestRabbitMQTemplateAssetMatchesScript(t *testing.T) {
	var tpl *builtinTemplate
	for i := range builtinTemplates {
		if builtinTemplates[i].name == "部署 RabbitMQ" {
			tpl = &builtinTemplates[i]
			break
		}
	}
	if tpl == nil {
		t.Fatal("缺少内置模板「部署 RabbitMQ」")
	}
	var needs []model.StackAssetNeed
	if err := json.Unmarshal([]byte(tpl.needAssets), &needs); err != nil || len(needs) != 1 {
		t.Fatalf("RabbitMQ 模板应声明 1 项资产: %v / %+v", err, needs)
	}
	// 默认镜像 3.11.15-management → 3.11 系列 → 插件 3.11.1
	if needs[0].Version != "3.11.1" || !strings.Contains(needs[0].FileName, "3.11.1.ez") {
		t.Fatalf("默认镜像应对应插件 3.11.1: %+v", needs[0])
	}
	script, err := loadBuiltinScript(*tpl)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "PLUGIN_VER=\"3.11.1\"") {
		t.Fatal("脚本的 3.11 分支版本与资产声明不一致")
	}
	if !strings.Contains(script, "跳过下载") {
		t.Fatal("脚本应在本地已有插件文件时跳过下载（优先走本地）")
	}
}
