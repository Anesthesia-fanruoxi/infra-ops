package repo

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"infra-ops/store"
)

func setupOrchRerunDB(t *testing.T) {
	t.Helper()
	if err := store.Open(filepath.Join(t.TempDir(), "orch-rerun.db")); err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	t.Cleanup(store.Close)
}

// seedRun 造一次运行与四行明细：
//
//	host1 seq1 success / host1 seq2 failed
//	host2 seq1 success / host2 seq2 skipped（因 host2 前序失败被连带跳过）
func seedRun(t *testing.T, status string) int64 {
	t.Helper()
	res, err := store.DB.Exec(
		`INSERT INTO orchestration_runs(orchestration_id,name,status,total_hosts,ok_hosts,fail_hosts,finished_at)
		 VALUES(1,'测试',?,2,1,1,datetime('now','localtime'))`, status)
	if err != nil {
		t.Fatalf("插入运行失败: %v", err)
	}
	runID, _ := res.LastInsertId()
	rows := []struct {
		hostID int64
		seq    int
		status string
		out    string
		errMsg string
	}{
		{1, 1, "success", "ok", ""},
		{1, 2, "failed", "boom", "脚本退出码 1"},
		{2, 1, "success", "ok", ""},
		{2, 2, "skipped", "", ""},
	}
	for _, r := range rows {
		if _, err := store.DB.Exec(
			`INSERT INTO orchestration_run_steps(run_id,host_id,host_name,host_ip,seq,status,attempt,output,error,finished_at)
			 VALUES(?,?,?,?,?,?,1,?,?,datetime('now','localtime'))`,
			runID, r.hostID, "h", "10.0.0.1", r.seq, r.status, r.out, r.errMsg); err != nil {
			t.Fatalf("插入明细失败: %v", err)
		}
	}
	return runID
}

func stepStatus(t *testing.T, runID int64, hostID int64, seq int) (status string, attempt int, output, errMsg string) {
	t.Helper()
	if err := store.DB.QueryRow(
		`SELECT status,attempt,output,error FROM orchestration_run_steps WHERE run_id=? AND host_id=? AND seq=?`,
		runID, hostID, seq).Scan(&status, &attempt, &output, &errMsg); err != nil {
		t.Fatalf("查明细失败: %v", err)
	}
	return
}

func TestPrepareRerunResetsOnlyUnsuccessful(t *testing.T) {
	setupOrchRerunDB(t)
	runID := seedRun(t, "failed")

	r := &OrchestrationRepo{}
	n, seqs, err := r.PrepareRerun(runID)
	if err != nil {
		t.Fatalf("PrepareRerun 失败: %v", err)
	}
	if n != 2 {
		t.Fatalf("应重置 2 行（failed + skipped），实际 %d", n)
	}
	if len(seqs) != 1 || seqs[0] != 2 {
		t.Fatalf("只有步骤 2 需要重跑，实际 %v", seqs)
	}

	// 成功单元必须原样保留：状态、输出都不动，重跑时引擎据此跳过
	if st, attempt, out, _ := stepStatus(t, runID, 1, 1); st != "success" || attempt != 1 || out != "ok" {
		t.Fatalf("成功单元被改动了: status=%s attempt=%d output=%q", st, attempt, out)
	}
	// 失败单元重置为 pending，旧的错误与尝试次数清掉（历史在日志里）
	if st, attempt, out, msg := stepStatus(t, runID, 1, 2); st != "pending" || attempt != 0 || out != "" || msg != "" {
		t.Fatalf("失败单元重置不正确: status=%s attempt=%d output=%q error=%q", st, attempt, out, msg)
	}
	// 连带跳过的单元也要重跑，否则失败的步骤补跑后后续步骤永远不执行
	if st, _, _, _ := stepStatus(t, runID, 2, 2); st != "pending" {
		t.Fatalf("跳过单元应重置为 pending，实际 %s", st)
	}

	var status string
	var okH, failH int
	var finished sql.NullString
	if err := store.DB.QueryRow(
		`SELECT status,ok_hosts,fail_hosts,finished_at FROM orchestration_runs WHERE id=?`, runID).
		Scan(&status, &okH, &failH, &finished); err != nil {
		t.Fatalf("查运行失败: %v", err)
	}
	if status != "running" || okH != 0 || failH != 0 || finished.Valid {
		t.Fatalf("运行应回到 running 且清空结果: status=%s ok=%d fail=%d finished=%v", status, okH, failH, finished)
	}

	// 已在跑：再次重跑被拒（并发双击保护）
	if _, _, err := r.PrepareRerun(runID); err == nil || !strings.Contains(err.Error(), "正在运行") {
		t.Fatalf("运行中应拒绝重跑，实际 err=%v", err)
	}
}

func TestPrepareRerunAllSuccessRollsBack(t *testing.T) {
	setupOrchRerunDB(t)
	res, err := store.DB.Exec(
		`INSERT INTO orchestration_runs(orchestration_id,name,status,total_hosts,ok_hosts,fail_hosts,finished_at)
		 VALUES(1,'全成功','success',1,1,0,datetime('now','localtime'))`)
	if err != nil {
		t.Fatalf("插入运行失败: %v", err)
	}
	runID, _ := res.LastInsertId()
	if _, err := store.DB.Exec(
		`INSERT INTO orchestration_run_steps(run_id,host_id,host_name,host_ip,seq,status,attempt,output,finished_at)
		 VALUES(?,1,'h','10.0.0.1',1,'success',1,'ok',datetime('now','localtime'))`, runID); err != nil {
		t.Fatalf("插入明细失败: %v", err)
	}

	r := &OrchestrationRepo{}
	if _, _, err := r.PrepareRerun(runID); err == nil || !strings.Contains(err.Error(), "没有需要重跑") {
		t.Fatalf("全成功应提示无需重跑，实际 err=%v", err)
	}

	// 无步骤可跑时必须整体回滚：不能把一次成功的运行改成 running
	var status string
	var finished sql.NullString
	if err := store.DB.QueryRow(`SELECT status,finished_at FROM orchestration_runs WHERE id=?`, runID).
		Scan(&status, &finished); err != nil {
		t.Fatalf("查运行失败: %v", err)
	}
	if status != "success" || !finished.Valid {
		t.Fatalf("无步骤可跑时应回滚运行状态: status=%s finished=%v", status, finished)
	}
}
