package repo

import (
	"fmt"
	"path/filepath"
	"testing"

	"infra-ops/store"
)

// setupHostListDB 独立临时库 + 25 台主机。
// 25 是刻意的：共享分页会把 page_size 钳到 100，但主机页早先传的是 20，
// 「第 21 台看不到/搜不到」就是这么来的。
func setupHostListDB(t *testing.T) *HostRepo {
	t.Helper()
	if err := store.Open(filepath.Join(t.TempDir(), "host-list.db")); err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	t.Cleanup(store.Close)

	if _, err := store.DB.Exec(
		`INSERT INTO credentials (id,name,type,username,encrypted_secret) VALUES (1,'c','password','root',x'00')`); err != nil {
		t.Fatalf("造凭据失败: %v", err)
	}
	for i := 1; i <= 25; i++ {
		if _, err := store.DB.Exec(
			`INSERT INTO hosts (id,name,ip,credential_id) VALUES (?,?,?,1)`,
			i, fmt.Sprintf("web-%02d", i), fmt.Sprintf("10.0.0.%d", i)); err != nil {
			t.Fatalf("造主机失败: %v", err)
		}
	}
	return NewHostRepo()
}

// TestHostListPagingAndAll 分页仍按原语义；pageSize<=0 表示不分页（前端 all=1 用）。
func TestHostListPagingAndAll(t *testing.T) {
	r := setupHostListDB(t)

	page, total, err := r.List("", "", "", "", "", "name", "asc", 1, 20)
	if err != nil {
		t.Fatalf("分页查询失败: %v", err)
	}
	if total != 25 || len(page) != 20 {
		t.Fatalf("分页应为 20/25，实际 %d/%d", len(page), total)
	}

	all, total, err := r.List("", "", "", "", "", "name", "asc", 1, 0)
	if err != nil {
		t.Fatalf("全量查询失败: %v", err)
	}
	if total != 25 || len(all) != 25 {
		t.Fatalf("不分页应返回全部 25 台，实际 %d/%d", len(all), total)
	}
	if all[0].Name != "web-01" || all[24].Name != "web-25" {
		t.Fatalf("排序不对：首 %q 尾 %q", all[0].Name, all[24].Name)
	}
}

// TestHostListKeywordAfterPage20 第 21 台之后的主机要能被关键字搜到（全库匹配，不是当前页匹配）。
func TestHostListKeywordAfterPage20(t *testing.T) {
	r := setupHostListDB(t)

	got, total, err := r.List("", "", "", "", "web-23", "name", "asc", 1, 0)
	if err != nil {
		t.Fatalf("关键字查询失败: %v", err)
	}
	if total != 1 || len(got) != 1 || got[0].Name != "web-23" {
		t.Fatalf("关键字应命中 web-23，实际 total=%d %+v", total, got)
	}

	// 按 IP 搜同样要落在数据库侧
	got, total, _ = r.List("", "", "", "", "10.0.0.24", "name", "asc", 1, 0)
	if total != 1 || len(got) != 1 || got[0].Name != "web-24" {
		t.Fatalf("按 IP 应命中 web-24，实际 total=%d %+v", total, got)
	}
}
