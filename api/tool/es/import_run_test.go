package es

import (
	"testing"
	"time"
)

// TestEnsureAutoTimestamp 没有时间字段时补 @timestamp（导入时间），已有值不覆盖。
func TestEnsureAutoTimestamp(t *testing.T) {
	doc := map[string]any{"message": "hello"}
	ensureAutoTimestamp(doc)
	s, ok := doc["@timestamp"].(string)
	if !ok {
		t.Fatalf("@timestamp 应为字符串，实际 %T", doc["@timestamp"])
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
		t.Fatalf("@timestamp 必须是 RFC3339 时间，实际 %q", s)
	}

	keep := map[string]any{"@timestamp": "2026-06-19T00:00:28Z"}
	ensureAutoTimestamp(keep)
	if keep["@timestamp"] != "2026-06-19T00:00:28Z" {
		t.Fatalf("已有 @timestamp 不应被覆盖，实际 %v", keep["@timestamp"])
	}
}
