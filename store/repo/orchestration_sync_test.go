package repo

import (
	"path/filepath"
	"testing"

	"infra-ops/model"
	"infra-ops/store"
)

func setupOrchSyncDB(t *testing.T) {
	t.Helper()
	if err := store.Open(filepath.Join(t.TempDir(), "orch-sync.db")); err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	t.Cleanup(store.Close)
}

// 追加步骤/主机只补 pending 明细；已成功的单元不动；被删掉的尾部新增步骤的 pending 明细要清掉。
func TestSyncRunStepRows(t *testing.T) {
	setupOrchSyncDB(t)

	res, err := store.DB.Exec(
		`INSERT INTO orchestration_runs(orchestration_id,name,status,total_hosts,finished_at)
		 VALUES(1,'t','success',1,datetime('now','localtime'))`)
	if err != nil {
		t.Fatalf("插入运行失败: %v", err)
	}
	runID, _ := res.LastInsertId()

	// 已成功单元（seq1/host1）与一条待删除的 pending（seq2/host9）
	if _, err := store.DB.Exec(
		`INSERT INTO orchestration_run_steps(run_id,host_id,host_name,host_ip,seq,status,attempt)
		 VALUES(?,1,'h1','10.0.0.1',1,'success',1)`, runID); err != nil {
		t.Fatalf("插入成功明细失败: %v", err)
	}
	delRes, err := store.DB.Exec(
		`INSERT INTO orchestration_run_steps(run_id,host_id,host_name,host_ip,seq,status,attempt)
		 VALUES(?,9,'h9','10.0.0.9',2,'pending',0)`, runID)
	if err != nil {
		t.Fatalf("插入待删明细失败: %v", err)
	}
	delID, _ := delRes.LastInsertId()

	repo := &OrchestrationRepo{}
	add := []model.OrchestrationRunStep{
		{HostID: 2, HostName: "h2", HostIP: "10.0.0.2", Seq: 1},                // 老步骤追加主机
		{HostID: 1, HostName: "h1", HostIP: "10.0.0.1", Seq: 2, TemplateID: 6}, // 新步骤
	}
	if err := repo.SyncRunStepRows(runID, add, []int64{delID}); err != nil {
		t.Fatalf("同步明细失败: %v", err)
	}

	if st, _, _, _ := stepStatus(t, runID, 1, 1); st != "success" {
		t.Fatalf("已成功单元不允许被改动，实际 %s", st)
	}
	if st, _, _, _ := stepStatus(t, runID, 2, 1); st != "pending" {
		t.Fatalf("老步骤新增主机应为 pending，实际 %s", st)
	}
	if st, _, _, _ := stepStatus(t, runID, 1, 2); st != "pending" {
		t.Fatalf("新增步骤应为 pending，实际 %s", st)
	}
	var cnt int
	if err := store.DB.QueryRow(
		`SELECT COUNT(*) FROM orchestration_run_steps WHERE run_id=? AND host_id=9`, runID).Scan(&cnt); err != nil {
		t.Fatalf("查待删明细失败: %v", err)
	}
	if cnt != 0 {
		t.Fatalf("被移除的尾部步骤明细应删除")
	}

	var total int
	if err := store.DB.QueryRow(`SELECT total_hosts FROM orchestration_runs WHERE id=?`, runID).Scan(&total); err != nil {
		t.Fatalf("查运行失败: %v", err)
	}
	if total != 2 {
		t.Fatalf("total_hosts 应刷新为 2，实际 %d", total)
	}
}

// LatestRun 取最近一条运行；GetRun 附带待执行单元数（用于「继续执行」入口）。
func TestLatestRunAndPending(t *testing.T) {
	setupOrchSyncDB(t)

	oldRes, _ := store.DB.Exec(`INSERT INTO orchestration_runs(orchestration_id,name,status,finished_at)
		VALUES(7,'old','success',datetime('now','localtime'))`)
	oldID, _ := oldRes.LastInsertId()
	newRes, _ := store.DB.Exec(`INSERT INTO orchestration_runs(orchestration_id,name,status,finished_at)
		VALUES(7,'new','failed',datetime('now','localtime'))`)
	newID, _ := newRes.LastInsertId()
	if newID <= oldID {
		t.Fatalf("用例前提失败：new run id 应更大")
	}
	for _, st := range []string{"success", "pending", "pending"} {
		if _, err := store.DB.Exec(
			`INSERT INTO orchestration_run_steps(run_id,host_id,seq,status,attempt) VALUES(?,1,1,?,1)`,
			newID, st); err != nil {
			t.Fatalf("插入明细失败: %v", err)
		}
	}

	repo := &OrchestrationRepo{}
	run, err := repo.LatestRun(7)
	if err != nil || run == nil {
		t.Fatalf("LatestRun 失败: %v", err)
	}
	if run.ID != newID {
		t.Fatalf("应取最近一条运行 %d，实际 %d", newID, run.ID)
	}
	if run.PendingSteps != 2 {
		t.Fatalf("pending_steps 应为 2，实际 %d", run.PendingSteps)
	}

	// 没有运行时返回 nil 而不是报错
	none, err := repo.LatestRun(999)
	if err != nil || none != nil {
		t.Fatalf("无运行应返回 nil，实际 run=%v err=%v", none, err)
	}
}
