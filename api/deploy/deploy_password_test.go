package deploy

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestRenderScriptSanitizesPasswordNewlines 密码变量会被嵌进目标机脚本（heredoc / 引号），
// 换行会把脚本结构拆断、让后续文本被当成命令执行。单行输入框挡不住直接调 API，
// 所以渲染期必须剥掉 CR/LF；同时不能误伤普通文本变量。
func TestRenderScriptSanitizesPasswordNewlines(t *testing.T) {
	raw := json.RawMessage(`[
		{"name":"elastic_password","label":"密码","default":"","required":false,"type":"password"},
		{"name":"note","label":"备注","default":"","required":false}
	]`)
	src := "IFS= read -r P <<'EOF'\n{{elastic_password}}\nEOF\necho {{note}}\n"

	out, err := RenderScript(src, raw, map[string]string{
		"elastic_password": "abc\ndef\rghi",
		"note":             "line1\nline2",
	})
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if !strings.Contains(out, "read -r P <<'EOF'\nabcdefghi\nEOF\n") {
		t.Fatalf("密码换行未被清洗，heredoc 结构可能被拆断: %q", out)
	}
	if !strings.Contains(out, "line1\nline2") {
		t.Fatalf("普通变量的换行不应被清洗: %q", out)
	}
}
