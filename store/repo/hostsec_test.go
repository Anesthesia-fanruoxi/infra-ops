package repo

import (
	"strings"
	"testing"

	"infra-ops/model"
	"infra-ops/store"
)

// TestHostsecSnapshotUpsert 按主机原始快照：同主机覆盖写（「每次分析清空重采」= UPSERT 语义）、
// 不同主机互不串、updated_at 落库、不存在返回 (nil, nil)。
func TestHostsecSnapshotUpsert(t *testing.T) {
	setupLogDB(t)
	r := NewHostsecReportRepo()

	if err := r.SaveSnapshot(&model.HostsecSnapshot{HostID: 1, HostName: "web-1", HostIP: "1.1.1.1",
		OS: "Rocky Linux 9.6", Raw: "===OS===\nrocky|Rocky"}); err != nil {
		t.Fatalf("首次落快照失败: %v", err)
	}
	if err := r.SaveSnapshot(&model.HostsecSnapshot{HostID: 2, HostName: "web-2", HostIP: "1.1.1.2",
		OS: "Ubuntu 22.04", Raw: "===OS===\nubuntu|Ubuntu"}); err != nil {
		t.Fatalf("第二台落快照失败: %v", err)
	}
	// 覆盖：同一主机再扫一次 → 只剩最新一份
	if err := r.SaveSnapshot(&model.HostsecSnapshot{HostID: 1, HostName: "web-1", HostIP: "1.1.1.1",
		OS: "Rocky Linux 9.6", Raw: "===OS===\nrocky|Rocky 9.6 NEW"}); err != nil {
		t.Fatalf("覆盖快照失败: %v", err)
	}

	s1, err := r.GetSnapshot(1)
	if err != nil || s1 == nil {
		t.Fatalf("取快照失败: %v", err)
	}
	if !strings.Contains(s1.Raw, "NEW") || s1.HostID != 1 {
		t.Fatalf("同主机应被覆盖为最新一份: %+v", s1)
	}
	if s1.UpdatedAt == "" {
		t.Fatal("updated_at 应落库")
	}
	s2, err := r.GetSnapshot(2)
	if err != nil || s2 == nil || s2.OS != "Ubuntu 22.04" {
		t.Fatalf("别的主机快照被串: %+v err=%v", s2, err)
	}
	if e, err := r.GetSnapshot(999); err != nil || e != nil {
		t.Fatalf("不存在应返回 (nil,nil): %v %v", e, err)
	}
}

// TestFusionRepo 融合分析记录：存 → 列表（不含正文）→ 读详情（含正文）→ 删。
func TestFusionRepo(t *testing.T) {
	setupLogDB(t)
	r := NewHostsecReportRepo()

	id, err := r.AddFusion(&model.HostsecFusion{
		HostIDs: "[1,2,3]", HostNames: "web-01、web-02、web-03", HostCount: 3,
		Content: "## 集群总体结论\n三台机器中 web-03 偏离基线。",
	})
	if err != nil || id <= 0 {
		t.Fatalf("落库失败: id=%d err=%v", id, err)
	}

	list, err := r.ListFusions(10)
	if err != nil || len(list) != 1 {
		t.Fatalf("列表 = %v, %v", list, err)
	}
	// 列表刻意不带正文：一篇几千字，几十条就很重
	if list[0].Content != "" {
		t.Fatalf("列表不该返回 content，实际 %q", list[0].Content)
	}
	if list[0].HostCount != 3 || !strings.Contains(list[0].HostNames, "web-03") {
		t.Fatalf("列表字段不对：%+v", list[0])
	}

	m, err := r.GetFusion(id)
	if err != nil || m == nil {
		t.Fatalf("读详情失败: %v", err)
	}
	if !strings.Contains(m.Content, "偏离基线") || m.HostIDs != "[1,2,3]" {
		t.Fatalf("详情内容不对：%+v", m)
	}

	if err := r.DeleteFusion(id); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := r.GetFusion(id); err == nil {
		t.Fatal("删除后不应还能读到")
	}
	if err := r.DeleteFusion(id); err == nil {
		t.Fatal("重复删除应报错（记录不存在）")
	}
}

// TestLatestByHost 列表页用的批量「最近一次报告」：
// 每台主机只取最新一份、没有报告的主机不出现在结果里、findings 原样返回给上层解析。
func TestLatestByHost(t *testing.T) {
	setupLogDB(t)
	r := NewHostsecReportRepo()

	// hosts.credential_id 是真实外键（store.Open 开了 PRAGMA foreign_keys），必须先造凭据
	if _, err := store.DB.Exec(
		`INSERT INTO credentials (id,name,type,username,encrypted_secret) VALUES (1,'c','password','root',x'00')`); err != nil {
		t.Fatalf("造凭据失败: %v", err)
	}
	for _, h := range []struct {
		id   int
		name string
	}{{1, "web-01"}, {2, "web-02"}, {3, "web-03"}} {
		if _, err := store.DB.Exec(
			`INSERT INTO hosts (id,name,ip,credential_id) VALUES (?,?,?,1)`,
			h.id, h.name, "10.0.0."+string(rune('0'+h.id))); err != nil {
			t.Fatalf("造主机失败: %v", err)
		}
	}

	// 主机 1 有两份报告（旧 + 新），主机 2 一份，主机 3 没有
	add := func(hostID int64, title string) int64 {
		id, err := r.Add(&model.HostsecReport{
			HostID: hostID, HostName: "h", HostIP: "1.1.1.1", OS: "Rocky 9.4",
			Findings: `[{"module":"网络","level":"danger","title":"` + title + `"}]`,
		})
		if err != nil {
			t.Fatalf("落报告失败: %v", err)
		}
		return id
	}
	_ = add(1, "old")
	newest := add(1, "new")
	only2 := add(2, "only")

	got, err := r.LatestByHost()
	if err != nil {
		t.Fatalf("批量查询失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("应只有 2 台有报告，实际 %d：%+v", len(got), got)
	}
	if got[1].ReportID != newest {
		t.Fatalf("主机 1 应取最新一份（%d），实际 %d", newest, got[1].ReportID)
	}
	if got[2].ReportID != only2 {
		t.Fatalf("主机 2 取错：%d", got[2].ReportID)
	}
	if _, ok := got[3]; ok {
		t.Fatal("没有报告的主机不该出现在结果里")
	}
	if !strings.Contains(got[1].Findings, `"new"`) {
		t.Fatalf("findings 应原样返回，实际 %q", got[1].Findings)
	}
}
