package deploy

import (
	"encoding/json"
	"strings"
	"testing"
)

// showIfVars 一份「互斥同组」的变量声明：eureka_url 与 nacos_addr 各自只在自己被选中时适用。
const showIfVars = `[
	{"name":"registry_type","label":"注册中心类型","default":"eureka","required":true,"type":"select","options":["eureka","nacos"]},
	{"name":"eureka_url","label":"Eureka 地址","default":"","required":true,"show_if":{"field":"registry_type","in":["eureka"]}},
	{"name":"nacos_addr","label":"Nacos 地址","default":"","required":true,"show_if":{"field":"registry_type","in":["nacos"]}}
]`

// TestRenderScriptShowIf 被 show_if 隐藏的变量不参与必填校验，可见的必填项照旧必须填写。
func TestRenderScriptShowIf(t *testing.T) {
	raw := json.RawMessage(showIfVars)

	// 默认 eureka：nacos_addr 不适用，缺它不应报错；未提供的占位符渲染为空串
	out, err := RenderScript("{{registry_type}}|{{eureka_url}}|{{nacos_addr}}", raw, map[string]string{
		"eureka_url": "http://1.2.3.4:8761",
	})
	if err != nil {
		t.Fatalf("隐藏项不应阻塞渲染: %v", err)
	}
	if out != "eureka|http://1.2.3.4:8761|" {
		t.Fatalf("渲染结果错误: %q", out)
	}

	// 选 eureka 但不填地址：可见的必填项仍要报错
	if _, err := RenderScript("x", raw, map[string]string{}); err == nil {
		t.Fatal("选择 eureka 时缺 eureka_url 应报错")
	}

	// 选 nacos：eureka_url 不适用（不再被要求），nacos_addr 必填
	if _, err := RenderScript("x", raw, map[string]string{"registry_type": "nacos"}); err == nil {
		t.Fatal("选择 nacos 时缺 nacos_addr 应报错")
	}
	if _, err := RenderScript("x", raw, map[string]string{
		"registry_type": "nacos", "nacos_addr": "1.2.3.4:8848",
	}); err != nil {
		t.Fatalf("选择 nacos 且已填地址不应报错: %v", err)
	}
}

// TestTplVarRoundTrip 模板增删改会经 parseVariables 解析后再序列化落库：
// options / show_if 必须原样保留，否则自定义下拉模板保存一次就丢选项。
func TestTplVarRoundTrip(t *testing.T) {
	raw := json.RawMessage(`[{"name":"mode","label":"模式","default":"db","required":true,"type":"select","options":[{"value":"db","label":"db"},{"value":"file","label":"file"}],"show_if":{"field":"kind","in":["sql"]}}]`)
	vars, err := parseVariables(raw)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	b, err := json.Marshal(vars)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var back []map[string]json.RawMessage
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if len(back) != 1 {
		t.Fatalf("变量数错误: %d", len(back))
	}
	if len(back[0]["options"]) == 0 {
		t.Fatal("options 在往返后丢失")
	}
	if len(back[0]["show_if"]) == 0 {
		t.Fatal("show_if 在往返后丢失")
	}
}

// TestRenderScriptNormalizesCRLF Windows 上编辑/粘贴的脚本可能带 CRLF，渲染期必须收敛为 LF：
// 否则目标机 bash 会把 "set -e\r" 当成带参数的 set，并在 case/esac 处报 unexpected token。
func TestRenderScriptNormalizesCRLF(t *testing.T) {
	raw := json.RawMessage(`[{"name":"n","label":"n","default":"","required":false}]`)
	src := "#!/bin/bash\r\nset -e\r\ncase \"${MODE}\" in eureka) echo ok;; esac\r\n"
	out, err := RenderScript(src, raw, nil)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if strings.Contains(out, "\r") {
		t.Fatalf("渲染结果仍残留 CR: %q", out)
	}
	if !strings.HasPrefix(out, "#!/bin/bash\nset -e\n") {
		t.Fatalf("换行未归一为 LF: %q", out)
	}
}
