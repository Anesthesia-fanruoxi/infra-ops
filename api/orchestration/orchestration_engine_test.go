package orchestration

import (
	"testing"

	"infra-ops/model"
	"infra-ops/store/repo"
)

// runnableCell 决定重跑时哪些单元要执行：已成功的必须跳过，否则会把装好的组件再装一遍。
func TestRunnableCell(t *testing.T) {
	cases := []struct {
		status string
		hostID int64
		dead   map[int64]bool
		want   bool
	}{
		{"pending", 1, nil, true},
		{"failed", 1, nil, true},
		{"running", 1, nil, true}, // 进程中断留下的行，重跑时继续执行
		{"success", 1, nil, false},
		{"skipped", 1, nil, false},
		{"pending", 2, map[int64]bool{2: true}, false}, // 前序失败被判死的主机不参与后续
		{"failed", 2, map[int64]bool{2: true}, false},
	}
	for _, c := range cases {
		cell := repo.RunStepRef{OrchestrationRunStep: model.OrchestrationRunStep{Status: c.status, HostID: c.hostID}}
		if got := runnableCell(cell, c.dead); got != c.want {
			t.Errorf("status=%s host=%d dead=%v: got %v want %v", c.status, c.hostID, c.dead, got, c.want)
		}
	}
}
