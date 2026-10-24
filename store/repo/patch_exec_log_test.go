package repo

import (
	"strings"
	"testing"

	"infra-ops/model"
	"infra-ops/store"
)

// TestPatchExecOutputsStreaming 流式输出分片（用户口径「直接流式写入本地数据库」）：
// 追加 → 按 seq 拼回完整输出 → 转存成功后按主机清理；空白片不落库；保留期回收残留。
func TestPatchExecOutputsStreaming(t *testing.T) {
	setupLogDB(t)
	r := NewPatchExecLogRepo()

	if err := r.AppendOutput("exec-9", 7, 1, "===CHUNK 1/1 START\n"); err != nil {
		t.Fatalf("追加分片失败: %v", err)
	}
	if err := r.AppendOutput("exec-9", 7, 2, "Nothing to do.\n===CHUNK-RC 1 0 END===\n"); err != nil {
		t.Fatalf("追加分片失败: %v", err)
	}
	if err := r.AppendOutput("exec-9", 8, 1, "other-host"); err != nil { // 不同主机互不串
		t.Fatalf("追加分片失败: %v", err)
	}
	if err := r.AppendOutput("exec-9", 7, 3, "   "); err != nil { // 空白分片静默跳过
		t.Fatalf("空白分片应静默跳过: %v", err)
	}

	full, err := r.OutputText("exec-9", 7)
	if err != nil {
		t.Fatalf("拼回失败: %v", err)
	}
	want := "===CHUNK 1/1 START\nNothing to do.\n===CHUNK-RC 1 0 END===\n"
	if full != want {
		t.Fatalf("分片拼回不对: %q", full)
	}

	// 转存成功后清理该主机分片，别的主机不受影响
	if err := r.DropOutput("exec-9", 7); err != nil {
		t.Fatalf("清理分片失败: %v", err)
	}
	if full, _ := r.OutputText("exec-9", 7); full != "" {
		t.Fatalf("清理后应为空: %q", full)
	}
	if full, _ := r.OutputText("exec-9", 8); full != "other-host" {
		t.Fatalf("别的主机分片不应被清: %q", full)
	}

	// 失败/崩溃残留的分片：保留期一并回收
	if _, err := store.DB.Exec(`UPDATE linux_patch_exec_outputs SET created_at = datetime('now','localtime','-40 days')`); err != nil {
		t.Fatalf("准备过期数据失败: %v", err)
	}
	if _, err := r.PurgeBefore(30); err != nil {
		t.Fatalf("保留期清理失败: %v", err)
	}
	if full, _ := r.OutputText("exec-9", 8); full != "" {
		t.Fatalf("过期分片应被回收: %q", full)
	}
}

// TestPatchExecLogListPreviewAndGetByID 列表 tail 只带末 300 字符预览（20 行不该驮几 MB），
// 详情按 id 拉全量（用户口径「执行明细要打全」）；不存在返回 (nil, nil)。
func TestPatchExecLogListPreviewAndGetByID(t *testing.T) {
	setupLogDB(t)
	r := NewPatchExecLogRepo()

	long := strings.Repeat("Verifying : cockpit-356.3-1.el9_8.rocky.0.1.x86_64 6/13\n", 150) // ~6KB
	if err := r.InsertBatch([]model.LinuxPatchExecLog{
		{RunKey: "exec-2", HostID: 1, HostName: "web-1", Advisories: "RLSA-1", AdvisoryCount: 1,
			Cmd: "dnf -y upgrade --advisory=RLSA-1", Status: "ok", Tail: long, StartedAt: "2026-10-16 15:00:00"},
	}); err != nil {
		t.Fatalf("写修复记录失败: %v", err)
	}

	list, total, err := r.List(model.PatchExecLogFilter{Page: 1, PageSize: 10})
	if err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("列表不对: total=%d len=%d err=%v", total, len(list), err)
	}
	if len(list[0].Tail) > 320 || !strings.HasPrefix(list[0].Tail, "…") {
		t.Fatalf("列表 tail 应为短预览（末 300 字符）: len=%d", len(list[0].Tail))
	}

	full, err := r.GetByID(list[0].ID)
	if err != nil || full == nil {
		t.Fatalf("GetByID 失败: %v", err)
	}
	if full.Tail != long {
		t.Fatalf("GetByID 应为全量输出: got %d bytes want %d", len(full.Tail), len(long))
	}
	if e, err := r.GetByID(999999); err != nil || e != nil {
		t.Fatalf("不存在应返回 (nil,nil): e=%v err=%v", e, err)
	}
}

// TestPatchExecLogInsertListPurge 修复执行记录：批量落库 / 新→旧列表 / 状态与关键字过滤 /
// 保留期清理。复用 mysql_log_test.go 的 setupLogDB（每用例独立临时库）。
func TestPatchExecLogInsertListPurge(t *testing.T) {
	setupLogDB(t)
	r := NewPatchExecLogRepo()

	rows := []model.LinuxPatchExecLog{
		{RunKey: "exec-1", HostID: 1, HostName: "web-1", HostIP: "1.1.1.1",
			Advisories: "RLSA-2025:10136,RLSA-2025:10137", AdvisoryCount: 2,
			Cmd:    "dnf -y upgrade --advisory=RLSA-2025:10136,RLSA-2025:10137",
			Status: "ok", RC: 0, HistoryID: "128",
			StartedAt: "2026-10-16 14:00:00", DurationMs: 1500},
		{RunKey: "exec-1", HostID: 2, HostName: "web-2", HostIP: "1.1.1.2",
			Advisories: "RLSA-2025:10379", AdvisoryCount: 1,
			Cmd:    "dnf -y upgrade --advisory=RLSA-2025:10379",
			Status: "fail", RC: 1, Tail: "Error: Transaction failed",
			IncludeRestart: true, StartedAt: "2026-10-16 14:01:00", DurationMs: 800},
	}
	if err := r.InsertBatch(rows); err != nil {
		t.Fatalf("写修复记录失败: %v", err)
	}

	// 列表：新 → 旧（失败那条后写，排最前），布尔列正确还原
	list, total, err := r.List(model.PatchExecLogFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("列修复记录失败: %v", err)
	}
	if total != 2 || len(list) != 2 {
		t.Fatalf("修复记录 = %d 条 / total=%d，期望 2/2", len(list), total)
	}
	if list[0].Status != "fail" || !list[0].IncludeRestart || list[0].Tail == "" {
		t.Fatalf("最新一条应是最初写入的失败记录且字段还原正确: %+v", list[0])
	}
	if list[1].HistoryID != "128" || list[1].DurationMs != 1500 || list[1].IncludeRestart {
		t.Fatalf("成功记录字段不对: %+v", list[1])
	}

	// 状态过滤
	failList, failTotal, err := r.List(model.PatchExecLogFilter{Status: "fail", Page: 1, PageSize: 10})
	if err != nil || failTotal != 1 || len(failList) != 1 || failList[0].HostName != "web-2" {
		t.Fatalf("状态过滤不对: total=%d list=%v err=%v", failTotal, failList, err)
	}

	// 关键字：命中主机名 / 公告号 / 命令
	for _, kw := range []string{"web-1", "RLSA-2025:10379", "--advisory=RLSA-2025:10136"} {
		kwList, kwTotal, err := r.List(model.PatchExecLogFilter{Keyword: kw, Page: 1, PageSize: 10})
		if err != nil || kwTotal != 1 || len(kwList) != 1 {
			t.Fatalf("关键字 %q 过滤不对: total=%d list=%v err=%v", kw, kwTotal, kwList, err)
		}
	}

	// 保留期清理：整体挪到 40 天前，按 30 天清 → 全清
	if _, err := store.DB.Exec(`UPDATE linux_patch_exec_logs SET created_at = datetime('now','localtime','-40 days')`); err != nil {
		t.Fatalf("准备过期数据失败: %v", err)
	}
	n, err := r.PurgeBefore(30)
	if err != nil || n != 2 {
		t.Fatalf("清理应删除 2 条: n=%d err=%v", n, err)
	}
	if _, total, _ := r.List(model.PatchExecLogFilter{Page: 1, PageSize: 10}); total != 0 {
		t.Fatalf("清理后应为空: total=%d", total)
	}
	if n, err := r.PurgeBefore(0); err != nil || n != 0 {
		t.Fatalf("days<=0 不应清理: n=%d err=%v", n, err)
	}
}
