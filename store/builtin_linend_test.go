package store

import (
	"strings"
	"testing"
)

// TestBuiltinScriptsUseLF 内置脚本（含注入的资产内容）必须是 LF 换行。
// CRLF 会让目标机 bash 直接解析失败：`set -e\r` 被当成带参数的 set，
// `case ... esac\r` 报 unexpected token，表现为「一行代码都没跑就 exit 2」。
func TestBuiltinScriptsUseLF(t *testing.T) {
	for _, tpl := range builtinTemplates {
		s, err := loadBuiltinScript(tpl)
		if err != nil {
			t.Fatalf("%s 装载失败: %v", tpl.name, err)
		}
		if strings.Contains(s, "\r") {
			t.Fatalf("%s 含 CR 换行（%s），请改为 LF：Windows 编辑器另存时选择「仅 LF」", tpl.name, tpl.path)
		}
	}
}
