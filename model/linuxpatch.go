package model

// LinuxPatchExecLog 漏洞修复的一次「块执行」记录（linux_patch_exec_logs）：
// 一块 = 一条实际下发的 dnf/yum upgrade --advisory=… 命令（最多 execChunkSize 条公告合并）。
// 内存执行任务 30 分钟即过期，这里是持久审计——审计页「修复记录」页签据此看历史。
type LinuxPatchExecLog struct {
	ID             int64  `json:"id"`
	RunKey         string `json:"run_key"` // 一次执行的编号（exec-…，同批多块共享）
	HostID         int64  `json:"host_id"`
	HostName       string `json:"host_name"`
	HostIP         string `json:"host_ip"`
	Advisories     string `json:"advisories"` // 逗号分隔公告号
	AdvisoryCount  int    `json:"advisory_count"`
	Cmd            string `json:"cmd"`        // 实际执行的命令原文
	Status         string `json:"status"`     // ok / fail
	RC             int    `json:"rc"`         // 命令退出码
	Tail           string `json:"tail"`       // 输出尾部（截断留档，排查用）
	HistoryID      string `json:"history_id"` // dnf 事务号（dnf history undo 回退用）
	IncludeRestart bool   `json:"include_restart"`
	StartedAt      string `json:"started_at"` // 主机侧本地时间
	DurationMs     int64  `json:"duration_ms"`
	CreatedAt      string `json:"created_at"`
}

// PatchExecLogFilter 修复记录的查询条件。
type PatchExecLogFilter struct {
	Status   string // ok / fail / 空=全部
	Keyword  string // 主机 / 公告号 / 命令
	Page     int
	PageSize int
}

// Offset 分页偏移。
func (f PatchExecLogFilter) Offset() int {
	if f.Page < 1 {
		return 0
	}
	return (f.Page - 1) * f.PageSize
}
