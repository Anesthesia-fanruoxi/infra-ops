// 编排存取层：定义/步骤 CRUD 与运行记录。
package repo

import (
	"database/sql"
	"fmt"
	"strings"

	"infra-ops/model"
	"infra-ops/store"
)

// OrchestrationRepo 任务编排存取。
type OrchestrationRepo struct{}

func NewOrchestrationRepo() *OrchestrationRepo { return &OrchestrationRepo{} }

const orchBaseCols = `o.id,o.name,o.description,o.exec_mode,o.enabled,o.created_at,o.updated_at,
	(SELECT COUNT(*) FROM orchestration_steps s WHERE s.orchestration_id=o.id) AS step_count`

const orchCols = orchBaseCols + `,
	r.id AS last_run_id, r.status AS last_run_status, r.ok_hosts, r.fail_hosts, r.total_hosts,
	(SELECT COUNT(*) FROM orchestration_run_steps ps WHERE ps.run_id=r.id AND ps.status='pending') AS pending_steps`

// List 全量任务记录列表（数量小，不分页）。
// 每条记录 LEFT JOIN 最近一次运行（id 最大），派生：
//
//	无运行 → not_started；最近运行 status=running → running；否则 → finished。
//
// stateFilter 可选：running / not_started / finished；为空返回全部。
func (r *OrchestrationRepo) List(stateFilter string) ([]model.Orchestration, error) {
	rows, err := store.DB.Query(`
		SELECT ` + orchCols + `
		FROM orchestrations o
		LEFT JOIN orchestration_runs r ON r.id = (
			SELECT MAX(id) FROM orchestration_runs rr WHERE rr.orchestration_id=o.id
		)
		ORDER BY o.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []model.Orchestration
	for rows.Next() {
		var o model.Orchestration
		var lastRunID sql.NullInt64
		var lastStatus sql.NullString
		var okH, failH, totalH, pendingH sql.NullInt64
		if err := rows.Scan(&o.ID, &o.Name, &o.Description, &o.ExecMode, &o.Enabled,
			&o.CreatedAt, &o.UpdatedAt, &o.StepCount,
			&lastRunID, &lastStatus, &okH, &failH, &totalH, &pendingH); err != nil {
			return nil, err
		}
		o.LastRunID = lastRunID.Int64
		o.Result = lastStatus.String
		o.OkHosts = int(okH.Int64)
		o.FailHosts = int(failH.Int64)
		o.TotalHosts = int(totalH.Int64)
		o.PendingSteps = int(pendingH.Int64)
		if !lastStatus.Valid || lastStatus.String == "" {
			o.State = "not_started"
		} else if lastStatus.String == "running" {
			o.State = "running"
		} else {
			o.State = "finished"
		}
		items = append(items, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if stateFilter != "" {
		filtered := make([]model.Orchestration, 0, len(items))
		for _, it := range items {
			if it.State == stateFilter {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	return items, nil
}

// HasRun 判断任务记录是否已有任何运行记录（一次性守卫用）。
func (r *OrchestrationRepo) HasRun(orchID int64) (bool, error) {
	var one int
	err := store.DB.QueryRow(`SELECT 1 FROM orchestration_runs WHERE orchestration_id=? LIMIT 1`, orchID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Get 编排详情（含步骤与步骤主机变量）。
func (r *OrchestrationRepo) Get(id int64) (*model.Orchestration, []model.OrchestrationStep, []model.OrchestrationStepVar, error) {
	var o model.Orchestration
	err := store.DB.QueryRow(`SELECT `+orchBaseCols+` FROM orchestrations o WHERE o.id=?`, id).
		Scan(&o.ID, &o.Name, &o.Description, &o.ExecMode, &o.Enabled, &o.CreatedAt, &o.UpdatedAt, &o.StepCount)
	if err == sql.ErrNoRows {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}

	rows, err := store.DB.Query(`
		SELECT s.id,s.orchestration_id,s.seq,s.template_id,t.name,s.params_json,s.host_scope,
			s.continue_on_error,s.retry_count,s.retry_interval_sec,s.timeout_sec
		FROM orchestration_steps s JOIN deploy_templates t ON t.id=s.template_id
		WHERE s.orchestration_id=? ORDER BY s.seq`, id)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()

	steps := []model.OrchestrationStep{}
	for rows.Next() {
		var st model.OrchestrationStep
		var cont int
		if err := rows.Scan(&st.ID, &st.OrchestrationID, &st.Seq, &st.TemplateID, &st.TemplateName,
			&st.ParamsJSON, &st.HostScope, &cont, &st.RetryCount, &st.RetryIntervalSec, &st.TimeoutSec); err != nil {
			return nil, nil, nil, err
		}
		st.ContinueOnError = cont == 1
		steps = append(steps, st)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}

	svars, err := r.stepVars(id)
	if err != nil {
		return nil, nil, nil, err
	}
	return &o, steps, svars, nil
}

// stepVars 步骤主机级变量覆盖。
func (r *OrchestrationRepo) stepVars(id int64) ([]model.OrchestrationStepVar, error) {
	rows, err := store.DB.Query(
		`SELECT seq,host_id,params_json FROM orchestration_step_host_vars WHERE orchestration_id=? ORDER BY seq,host_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	svars := []model.OrchestrationStepVar{}
	for rows.Next() {
		var sv model.OrchestrationStepVar
		if err := rows.Scan(&sv.Seq, &sv.HostID, &sv.ParamsJSON); err != nil {
			return nil, err
		}
		svars = append(svars, sv)
	}
	return svars, rows.Err()
}

// Save 新建或更新编排（步骤/步骤变量全量替换）。返回编排 ID。
func (r *OrchestrationRepo) Save(o *model.Orchestration, steps []model.OrchestrationStep,
	stepVars []model.OrchestrationStepVar) (int64, error) {
	tx, err := store.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	enabled := 0
	if o.Enabled {
		enabled = 1
	}
	if o.ID > 0 {
		res, err := tx.Exec(
			`UPDATE orchestrations SET name=?,description=?,exec_mode=?,enabled=?,updated_at=datetime('now','localtime') WHERE id=?`,
			o.Name, o.Description, o.ExecMode, enabled, o.ID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return 0, sql.ErrNoRows
		}
		if _, err := tx.Exec(`DELETE FROM orchestration_steps WHERE orchestration_id=?`, o.ID); err != nil {
			return 0, err
		}
	} else {
		res, err := tx.Exec(
			`INSERT INTO orchestrations(name,description,exec_mode,enabled) VALUES(?,?,?,?)`,
			o.Name, o.Description, o.ExecMode, enabled)
		if err != nil {
			return 0, fmt.Errorf("create orchestration: %w", err)
		}
		o.ID, err = res.LastInsertId()
		if err != nil {
			return 0, err
		}
	}
	for i := range steps {
		st := steps[i]
		cont := 0
		if st.ContinueOnError {
			cont = 1
		}
		if _, err := tx.Exec(
			`INSERT INTO orchestration_steps(orchestration_id,seq,template_id,params_json,host_scope,continue_on_error,retry_count,retry_interval_sec,timeout_sec)
			 VALUES(?,?,?,?,?,?,?,?,?)`,
			o.ID, i+1, st.TemplateID, orDefaultJSON(st.ParamsJSON), orDefaultJSON(st.HostScope), cont,
			st.RetryCount, st.RetryIntervalSec, st.TimeoutSec); err != nil {
			return 0, fmt.Errorf("save step %d: %w", i+1, err)
		}
	}
	if _, err := tx.Exec(`DELETE FROM orchestration_step_host_vars WHERE orchestration_id=?`, o.ID); err != nil {
		return 0, err
	}
	for _, sv := range stepVars {
		if _, err := tx.Exec(
			`INSERT INTO orchestration_step_host_vars(orchestration_id,seq,host_id,params_json) VALUES(?,?,?,?)`,
			o.ID, sv.Seq, sv.HostID, orDefaultJSON(sv.ParamsJSON)); err != nil {
			return 0, fmt.Errorf("save step var seq=%d host=%d: %w", sv.Seq, sv.HostID, err)
		}
	}
	return o.ID, tx.Commit()
}

// Delete 删除任务记录（事务）：删编排（级联 steps / step_host_vars）+ 显式删运行记录。
// orchestration_runs 无外键，run_steps 随 run 级联删除（表内已建级联）。
func (r *OrchestrationRepo) Delete(id int64) error {
	tx, err := store.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM orchestration_runs WHERE orchestration_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM orchestrations WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func orDefaultJSON(s string) string {
	if s == "" {
		return "{}"
	}
	return s
}

// CreateRun 建运行实例并批量写入全部 pending 明细。
func (r *OrchestrationRepo) CreateRun(run *model.OrchestrationRun, steps []model.OrchestrationRunStep) (int64, error) {
	tx, err := store.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`INSERT INTO orchestration_runs(orchestration_id,name,exec_mode,status,total_hosts,trigger_type,host_ids)
		 VALUES(?,?,?,'running',?,?,?)`,
		run.OrchestrationID, run.Name, run.ExecMode, run.TotalHosts, run.TriggerType, run.HostIDs)
	if err != nil {
		return 0, fmt.Errorf("create run: %w", err)
	}
	runID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, st := range steps {
		if _, err := tx.Exec(
			`INSERT INTO orchestration_run_steps(run_id,host_id,host_name,host_ip,seq,template_id,template_name,status)
			 VALUES(?,?,?,?,?,?,?,'pending')`,
			runID, st.HostID, st.HostName, st.HostIP, st.Seq, st.TemplateID, st.TemplateName); err != nil {
			return 0, err
		}
	}
	return runID, tx.Commit()
}

// RunStepRef 运行明细引用（含行 ID 供状态回写）。
type RunStepRef struct {
	model.OrchestrationRunStep
	RecID int64
}

// RunSteps 运行明细（按主机、步骤排序）。
func (r *OrchestrationRepo) RunSteps(runID int64) ([]RunStepRef, error) {
	rows, err := store.DB.Query(
		`SELECT id,run_id,host_id,host_name,host_ip,seq,template_id,template_name,status,attempt,output,error,started_at,finished_at
		 FROM orchestration_run_steps WHERE run_id=? ORDER BY host_id,seq`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []RunStepRef{}
	for rows.Next() {
		var it RunStepRef
		if err := rows.Scan(&it.RecID, &it.RunID, &it.HostID, &it.HostName, &it.HostIP, &it.Seq,
			&it.TemplateID, &it.TemplateName, &it.Status, &it.Attempt, &it.Output, &it.Error,
			&it.StartedAt, &it.FinishedAt); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// UpdateRunStepStatus 回写单步状态与输出。
func (r *OrchestrationRepo) UpdateRunStepStatus(recID int64, status string, attempt int, output, errMsg string) error {
	_, err := store.DB.Exec(
		`UPDATE orchestration_run_steps SET status=?, attempt=?, output=CASE WHEN ?<>'' THEN ? ELSE output END, error=?,
		 started_at=COALESCE(started_at, datetime('now','localtime')),
		 finished_at=CASE WHEN ? IN ('success','failed','skipped') THEN datetime('now','localtime') ELSE finished_at END
		 WHERE id=?`,
		status, attempt, output, output, errMsg, status, recID)
	return err
}

// SkipRemaining 将某主机尚未执行的后续步骤标记 skipped。
func (r *OrchestrationRepo) SkipRemaining(runID, hostID int64, afterSeq int) error {
	_, err := store.DB.Exec(
		`UPDATE orchestration_run_steps SET status='skipped',
		 finished_at=datetime('now','localtime')
		 WHERE run_id=? AND host_id=? AND seq>? AND status='pending'`, runID, hostID, afterSeq)
	return err
}

// PrepareRerun 把一次已结束运行里「未成功」的明细重置为待执行，供重跑失败步骤。
//
// 成功单元保持 success 不动：引擎只执行 pending/failed/running 行，重跑时自然不会重跑它们，
// 于是「已成功的步骤自动跳过」不需要额外状态，也不会把已装好的组件再装一遍。
// 同一事务里先用 status<>'running' 抢占运行状态：并发点两次只有一次能进来。
// 返回重置的明细行数与涉及的步骤号（调用方按步骤写分界日志）。
func (r *OrchestrationRepo) PrepareRerun(runID int64) (int64, []int, error) {
	tx, err := store.DB.Begin()
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`UPDATE orchestration_runs SET status='running', ok_hosts=0, fail_hosts=0, finished_at=NULL
		 WHERE id=? AND status<>'running'`, runID)
	if err != nil {
		return 0, nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM orchestration_runs WHERE id=?`, runID).Scan(&one); err == sql.ErrNoRows {
			return 0, nil, fmt.Errorf("运行记录不存在")
		}
		return 0, nil, fmt.Errorf("任务正在运行，无需重跑")
	}

	// 失败 / 跳过（因前序失败被连带跳过）/ 中断（进程退出留下的 pending、running）都要重跑；
	// success 不动。清掉上一次的 error/output/时间戳，重跑结果由引擎重新写入，历史看日志。
	res, err = tx.Exec(
		`UPDATE orchestration_run_steps
		 SET status='pending', attempt=0, output='', error='', started_at=NULL, finished_at=NULL
		 WHERE run_id=? AND status IN ('failed','skipped','pending','running')`, runID)
	if err != nil {
		return 0, nil, err
	}
	reset, _ := res.RowsAffected()
	if reset == 0 {
		return 0, nil, fmt.Errorf("没有需要重跑的步骤（全部已成功）")
	}

	rows, err := tx.Query(
		`SELECT DISTINCT seq FROM orchestration_run_steps WHERE run_id=? AND status='pending' ORDER BY seq`, runID)
	if err != nil {
		return 0, nil, err
	}
	seqs := []int{}
	for rows.Next() {
		var seq int
		if err := rows.Scan(&seq); err != nil {
			rows.Close()
			return 0, nil, err
		}
		seqs = append(seqs, seq)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, nil, err
	}
	rows.Close()

	return reset, seqs, tx.Commit()
}

// FinishRun 汇总主机成败并落终态。一台主机存在 failed 步骤即失败。
func (r *OrchestrationRepo) FinishRun(runID int64) (string, error) {
	var failN, okN sql.NullInt64
	err := store.DB.QueryRow(`
		SELECT
		  SUM(CASE WHEN cnt>0 THEN 1 ELSE 0 END),
		  SUM(CASE WHEN cnt=0 THEN 1 ELSE 0 END)
		FROM (
		  SELECT host_id, SUM(CASE WHEN status='failed' THEN 1 ELSE 0 END) AS cnt
		  FROM orchestration_run_steps WHERE run_id=? GROUP BY host_id
		)`, runID).Scan(&failN, &okN)
	if err != nil {
		return "", err
	}
	fails, oks := int(failN.Int64), int(okN.Int64)

	status := "failed"
	switch {
	case fails == 0 && oks > 0:
		status = "success"
	case fails > 0 && oks > 0:
		status = "partial"
	}
	_, uerr := store.DB.Exec(
		`UPDATE orchestration_runs SET status=?, ok_hosts=?, fail_hosts=?, finished_at=datetime('now','localtime') WHERE id=?`,
		status, oks, fails, runID)
	return status, uerr
}

// GetRun 单条运行记录（附待执行单元数）。
func (r *OrchestrationRepo) GetRun(id int64) (*model.OrchestrationRun, error) {
	it := &model.OrchestrationRun{}
	err := store.DB.QueryRow(
		`SELECT id,orchestration_id,name,exec_mode,status,total_hosts,ok_hosts,fail_hosts,trigger_type,
			created_at,finished_at,
			(SELECT COUNT(*) FROM orchestration_run_steps ps WHERE ps.run_id=orchestration_runs.id AND ps.status='pending')
		 FROM orchestration_runs WHERE id=?`, id).
		Scan(&it.ID, &it.OrchestrationID, &it.Name, &it.ExecMode, &it.Status,
			&it.TotalHosts, &it.OkHosts, &it.FailHosts, &it.TriggerType, &it.CreatedAt, &it.FinishedAt,
			&it.PendingSteps)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return it, nil
}

// LatestRun 编排最近一次运行（没有则返回 nil）。
func (r *OrchestrationRepo) LatestRun(orchID int64) (*model.OrchestrationRun, error) {
	var id int64
	err := store.DB.QueryRow(
		`SELECT id FROM orchestration_runs WHERE orchestration_id=? ORDER BY id DESC LIMIT 1`, orchID).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return r.GetRun(id)
}

// SyncRunStepRows 把定义里新增的「步骤×主机」补成 pending 明细，并删掉已从定义移除的 pending 明细。
//
// 只动 pending：已成功/已失败的单元保持原状（继续执行时引擎据此跳过或重试）。
// delIDs 只会来自「仍是 pending、且已从编排定义里删除」的尾部新增步骤，调用方负责判定。
func (r *OrchestrationRepo) SyncRunStepRows(runID int64, add []model.OrchestrationRunStep, delIDs []int64) error {
	if len(add) == 0 && len(delIDs) == 0 {
		return nil
	}
	tx, err := store.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, st := range add {
		if _, err := tx.Exec(
			`INSERT INTO orchestration_run_steps(run_id,host_id,host_name,host_ip,seq,template_id,template_name,status)
			 VALUES(?,?,?,?,?,?,?,'pending')`,
			runID, st.HostID, st.HostName, st.HostIP, st.Seq, st.TemplateID, st.TemplateName); err != nil {
			return fmt.Errorf("append run step seq=%d host=%d: %w", st.Seq, st.HostID, err)
		}
	}
	for _, id := range delIDs {
		if _, err := tx.Exec(
			`DELETE FROM orchestration_run_steps WHERE id=? AND run_id=? AND status='pending'`, id, runID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`UPDATE orchestration_runs
		 SET total_hosts=(SELECT COUNT(DISTINCT host_id) FROM orchestration_run_steps WHERE run_id=?)
		 WHERE id=?`, runID, runID); err != nil {
		return err
	}
	return tx.Commit()
}

// CleanupRunsBefore 清理超期已结束的任务记录（连带运行与明细）。
// 派生状态下只删运行会让已结束记录「复活」为未开始，必须连带删记录：
//  1. 收集 finished_at 超期的已结束运行 → orchestration_id 去重集合
//  2. 排除存在 status='running' 运行的编排（防误杀进行中任务）
//  3. 事务：删运行 + 删编排（级联明细）
//  4. 附带清扫孤儿运行（orchestration_id 已不在 orchestrations 表中的行）
//
// 返回清理的编排记录数。
func (r *OrchestrationRepo) CleanupRunsBefore(days int) (int64, error) {
	cutoff := fmt.Sprintf("-%d days", days)
	rows, err := store.DB.Query(
		`SELECT DISTINCT orchestration_id FROM orchestration_runs
		 WHERE finished_at IS NOT NULL AND finished_at < datetime('now','localtime', ?)`,
		cutoff)
	if err != nil {
		return 0, err
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	// 排除仍有 running 运行的编排（存量多运行数据兜底）
	if len(ids) > 0 {
		ph := strings.TrimRight(strings.Repeat("?,", len(ids)), ",")
		args := make([]any, 0, len(ids))
		for _, id := range ids {
			args = append(args, id)
		}
		runningRows, err := store.DB.Query(
			`SELECT DISTINCT orchestration_id FROM orchestration_runs
			 WHERE orchestration_id IN (`+ph+`) AND status='running'`, args...)
		if err != nil {
			return 0, err
		}
		runningSet := map[int64]bool{}
		for runningRows.Next() {
			var id int64
			if err := runningRows.Scan(&id); err != nil {
				runningRows.Close()
				return 0, err
			}
			runningSet[id] = true
		}
		runningRows.Close()
		kept := ids[:0]
		for _, id := range ids {
			if !runningSet[id] {
				kept = append(kept, id)
			}
		}
		ids = kept
	}

	tx, err := store.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// 清扫孤儿运行（编排已不存在）
	if _, err := tx.Exec(
		`DELETE FROM orchestration_runs
		 WHERE orchestration_id NOT IN (SELECT id FROM orchestrations)`); err != nil {
		return 0, err
	}

	var deleted int64
	if len(ids) > 0 {
		ph := strings.TrimRight(strings.Repeat("?,", len(ids)), ",")
		args := make([]any, 0, len(ids))
		for _, id := range ids {
			args = append(args, id)
		}
		res, err := tx.Exec(`DELETE FROM orchestration_runs WHERE orchestration_id IN (`+ph+`)`, args...)
		if err != nil {
			return 0, err
		}
		res, err = tx.Exec(`DELETE FROM orchestrations WHERE id IN (`+ph+`)`, args...)
		if err != nil {
			return 0, err
		}
		deleted, err = res.RowsAffected()
		if err != nil {
			return 0, err
		}
	}
	return deleted, tx.Commit()
}
