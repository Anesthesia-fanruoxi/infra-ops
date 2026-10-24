package deploy

import (
	"strings"
	"testing"
)

// TestStreamTeeNilOnLogNoShortWrite 回归：无 onLog（漏洞扫描等只取最终输出的调用）时，
// 连续超过 16KB 的输出必须原样收下并返回满写 —— 旧实现会截断待发区并短写，
// 触发 x/crypto io.Copy 的 "short write"，整次远程执行被判失败。
func TestStreamTeeNilOnLogNoShortWrite(t *testing.T) {
	tw := &streamTee{}
	for i := 0; i < 4; i++ {
		chunk := make([]byte, 512<<10)
		n, err := tw.Write(chunk)
		if err != nil || n != len(chunk) {
			t.Fatalf("第 %d 次 Write 短写: n=%d err=%v", i, n, err)
		}
	}
	// 超限截断：保留到 outputLimit 字节，且必须带截断提示（静默截断曾让数据缺失难定位）
	snap := tw.Snapshot()
	if len(snap) <= outputLimit || !strings.Contains(snap, "已截断") {
		t.Fatalf("快照应保留 %d 字节上限并带截断提示，实际 %d 字节", outputLimit, len(snap))
	}
	if len(snap[:outputLimit]) != outputLimit {
		t.Fatalf("快照正文应为 %d 字节", outputLimit)
	}
}

// TestStreamTeeWithOnLogKeepsAll 有订阅者：单块大于增量区也要全额吐出、不丢字节。
func TestStreamTeeWithOnLogKeepsAll(t *testing.T) {
	var got int
	tw := &streamTee{onLog: func(s string) { got += len(s) }}
	for i := 0; i < 3; i++ {
		chunk := make([]byte, 20<<10)
		if n, err := tw.Write(chunk); err != nil || n != len(chunk) {
			t.Fatalf("Write 短写: n=%d err=%v", n, err)
		}
	}
	tw.Flush()
	if want := 3 * (20 << 10); got != want {
		t.Fatalf("增量共 %d 字节，应 %d（不许丢）", got, want)
	}
}
