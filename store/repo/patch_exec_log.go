package repo

import (
	"database/sql"
	"fmt"
	"strings"

	"infra-ops/model"
	"infra-ops/store"
)

// PatchExecLogRepo 漏洞修复的远程执行记录（linux_patch_exec_logs，见 migrateV38）。
// 按块记录：一块 = 一条实际下发的 dnf/yum upgrade --advisory=… 命令与它的结果。
type PatchExecLogRepo struct{}

func NewPatchExecLogRepo() *PatchExecLogRepo { return &PatchExecLogRepo{} }

// InsertBatch 落一批执行记录（同一次执行一台主机的多个块一次写入）。
func (r *PatchExecLogRepo) InsertBatch(rows []model.LinuxPatchExecLog) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := store.DB.Begin()
	if err != nil {
		return fmt.Errorf("patch exec log begin: %w", err)
	}
	defer tx.Rollback()
	for i := range rows {
		e := &rows[i]
		if _, err := tx.Exec(
			`INSERT INTO linux_patch_exec_logs(run_key, host_id, host_name, host_ip, advisories,
			   advisory_count, cmd, status, rc, tail, history_id, include_restart, started_at, duration_ms)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			e.RunKey, e.HostID, e.HostName, e.HostIP, e.Advisories,
			e.AdvisoryCount, e.Cmd, e.Status, e.RC, e.Tail, e.HistoryID,
			boolInt(e.IncludeRestart), e.StartedAt, e.DurationMs); err != nil {
			return fmt.Errorf("patch exec log insert: %w", err)
		}
	}
	return tx.Commit()
}

const patchExecLogColumns = `id, run_key, host_id, host_name, host_ip, advisories, advisory_count,
	cmd, status, rc, tail, history_id, include_restart, started_at, duration_ms, created_at`

// patchExecLogListColumns 列表专用列：tail 只带末 300 字符预览（完整输出可达几十 KB，
// 列表 20 行不该驮几 MB；要点「查看」时前端再按 id 拉全量，见 GetByID）。
const patchExecLogListColumns = `id, run_key, host_id, host_name, host_ip, advisories, advisory_count,
	cmd, status, rc,
	CASE WHEN length(tail) > 300 THEN '…' || substr(tail, -300) ELSE tail END AS tail,
	history_id, include_restart, started_at, duration_ms, created_at`

// List 分页取修复记录（新 → 旧）。tail 为预览（末 300 字符），全量走 GetByID。
func (r *PatchExecLogRepo) List(f model.PatchExecLogFilter) ([]model.LinuxPatchExecLog, int, error) {
	conds := []string{"1=1"}
	args := []interface{}{}
	if f.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, f.Status)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + kw + "%"
		conds = append(conds, "(host_name LIKE ? OR host_ip LIKE ? OR advisories LIKE ? OR cmd LIKE ?)")
		args = append(args, like, like, like, like)
	}
	where := strings.Join(conds, " AND ")

	var total int
	if err := store.DB.QueryRow(`SELECT COUNT(*) FROM linux_patch_exec_logs WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("patch exec log count: %w", err)
	}
	rows, err := store.DB.Query(`SELECT `+patchExecLogListColumns+` FROM linux_patch_exec_logs WHERE `+where+
		` ORDER BY id DESC LIMIT ? OFFSET ?`, withPage(args, f.PageSize, f.Offset())...)
	if err != nil {
		return nil, 0, fmt.Errorf("patch exec log list: %w", err)
	}
	defer rows.Close()

	out := []model.LinuxPatchExecLog{}
	for rows.Next() {
		var e model.LinuxPatchExecLog
		var includeRestart int
		if err := rows.Scan(&e.ID, &e.RunKey, &e.HostID, &e.HostName, &e.HostIP, &e.Advisories,
			&e.AdvisoryCount, &e.Cmd, &e.Status, &e.RC, &e.Tail, &e.HistoryID, &includeRestart,
			&e.StartedAt, &e.DurationMs, &e.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("patch exec log scan: %w", err)
		}
		e.IncludeRestart = includeRestart != 0
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// GetByID 取单条记录（含完整输出 tail）；不存在返回 (nil, nil)。
func (r *PatchExecLogRepo) GetByID(id int64) (*model.LinuxPatchExecLog, error) {
	var e model.LinuxPatchExecLog
	var includeRestart int
	err := store.DB.QueryRow(`SELECT `+patchExecLogColumns+` FROM linux_patch_exec_logs WHERE id = ?`, id).
		Scan(&e.ID, &e.RunKey, &e.HostID, &e.HostName, &e.HostIP, &e.Advisories,
			&e.AdvisoryCount, &e.Cmd, &e.Status, &e.RC, &e.Tail, &e.HistoryID, &includeRestart,
			&e.StartedAt, &e.DurationMs, &e.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("patch exec log get: %w", err)
	}
	e.IncludeRestart = includeRestart != 0
	return &e, nil
}

// ---------------- 流式输出分片（linux_patch_exec_outputs，migrateV39） ----------------
//
// 执行输出在 onLog 回调里边流边追加写库（用户口径「直接流式写入本地数据库」）：
// 解析从拼回的完整内容做（不受会话快照 1MB 上限影响），应用中途关闭也不丢已产出日志。
// 成功转存成按块记录（linux_patch_exec_logs）后分片即删；失败/残留由保留期回收。

// AppendOutput 追加一片输出（seq 从 1 递增；由 streamTee 的节流回调串行调用）。
func (r *PatchExecLogRepo) AppendOutput(runKey string, hostID int64, seq int, content string) error {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	if _, err := store.DB.Exec(
		`INSERT INTO linux_patch_exec_outputs(run_key, host_id, seq, content) VALUES(?,?,?,?)`,
		runKey, hostID, seq, content); err != nil {
		return fmt.Errorf("patch exec output append: %w", err)
	}
	return nil
}

// OutputText 拼回某主机本次执行的完整输出（按 seq 升序）。
func (r *PatchExecLogRepo) OutputText(runKey string, hostID int64) (string, error) {
	rows, err := store.DB.Query(
		`SELECT content FROM linux_patch_exec_outputs WHERE run_key = ? AND host_id = ? ORDER BY seq ASC`,
		runKey, hostID)
	if err != nil {
		return "", fmt.Errorf("patch exec output read: %w", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return "", fmt.Errorf("patch exec output scan: %w", err)
		}
		b.WriteString(c)
	}
	return b.String(), rows.Err()
}

// DropOutput 删除某主机本次执行的分片（成功转存成按块记录后调用）。
func (r *PatchExecLogRepo) DropOutput(runKey string, hostID int64) error {
	if _, err := store.DB.Exec(
		`DELETE FROM linux_patch_exec_outputs WHERE run_key = ? AND host_id = ?`, runKey, hostID); err != nil {
		return fmt.Errorf("patch exec output drop: %w", err)
	}
	return nil
}

// PurgeBefore 删除保留期之前的修复记录，返回清理条数；days <= 0 时不清理。
// 与其余日志同源保留期（setting.SettingLogRetentionDays）；流式输出分片的残留
// （失败/崩溃未转存的）一并按同保留期清理。
func (r *PatchExecLogRepo) PurgeBefore(days int) (int64, error) {
	if days <= 0 {
		return 0, nil
	}
	if _, err := store.DB.Exec(
		`DELETE FROM linux_patch_exec_outputs WHERE created_at < datetime('now','localtime', ?)`,
		fmt.Sprintf("-%d days", days)); err != nil {
		return 0, fmt.Errorf("patch exec output purge: %w", err)
	}
	res, err := store.DB.Exec(
		`DELETE FROM linux_patch_exec_logs WHERE created_at < datetime('now','localtime', ?)`,
		fmt.Sprintf("-%d days", days))
	if err != nil {
		return 0, fmt.Errorf("patch exec log purge: %w", err)
	}
	return res.RowsAffected()
}
