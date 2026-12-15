package repo

import (
	"testing"

	"infra-ops/model"
	"infra-ops/store"
)

func mk(id int64, name, ip string) model.Host {
	return model.Host{ID: id, Name: name, IP: ip}
}

func ids(hs []model.Host) []int64 {
	out := make([]int64, len(hs))
	for i := range hs {
		out[i] = hs[i].ID
	}
	return out
}

func eq(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSortHostsByNameAsc(t *testing.T) {
	hs := []model.Host{mk(1, "web2", "2.2.2.2"), mk(2, "Web10", "1.1.1.1"), mk(3, "db", "3.3.3.3")}
	SortHosts(hs, "name", "asc")
	// 忽略大小写：db < Web10 < web2
	if got := ids(hs); !eq(got, []int64{3, 2, 1}) {
		t.Fatalf("name asc = %v", got)
	}
}

func TestSortHostsByIPNumeric(t *testing.T) {
	hs := []model.Host{mk(1, "a", "10.0.0.2"), mk(2, "b", "2.0.0.1"), mk(3, "c", "192.168.1.5"), mk(4, "d", "bad-ip")}
	SortHosts(hs, "ip", "asc")
	// 数值序：2.0.0.1 < 10.0.0.2 < 192.168.1.5，非法 IP 最后
	if got := ids(hs); !eq(got, []int64{2, 1, 3, 4}) {
		t.Fatalf("ip asc = %v", got)
	}
	SortHosts(hs, "ip", "desc")
	if got := ids(hs); !eq(got, []int64{4, 3, 1, 2}) {
		t.Fatalf("ip desc = %v", got)
	}
}

func TestSortHostsDefaultIsName(t *testing.T) {
	hs := []model.Host{mk(2, "b", "9.9.9.9"), mk(1, "a", "8.8.8.8")}
	SortHosts(hs, "", "") // 空参数回退默认主机名升序
	if got := ids(hs); !eq(got, []int64{1, 2}) {
		t.Fatalf("default = %v", got)
	}
}

// TestHostTagOptions 标签枚举：老数据（只有 tag）与新数据（tags 数组）要合并计数，
// 同一台主机的 tag 与 tags[0] 不能各算一次。
func TestHostTagOptions(t *testing.T) {
	setupLogDB(t)
	r := NewHostRepo()

	if _, err := store.DB.Exec(
		`INSERT INTO credentials (id,name,type,username,encrypted_secret) VALUES (1,'c','password','root',x'00')`); err != nil {
		t.Fatalf("造凭据失败: %v", err)
	}
	rows := []struct {
		name, ip, tag, tags string
	}{
		{"old-1", "10.0.0.1", "web", "[]"},             // 老数据：只有单值
		{"old-2", "10.0.0.2", "web", "[]"},             // 老数据，同标签
		{"new-1", "10.0.0.3", "web", `["web","prod"]`}, // 新数据：tags 里也有 web（不该重复计数）
		{"new-2", "10.0.0.4", "db", `["db","prod"]`},   // 新数据
	}
	for _, h := range rows {
		if _, err := store.DB.Exec(
			`INSERT INTO hosts(name,ip,tag,tags,credential_id) VALUES(?,?,?,?,1)`,
			h.name, h.ip, h.tag, h.tags); err != nil {
			t.Fatalf("造主机失败: %v", err)
		}
	}

	opts, err := r.TagOptions()
	if err != nil {
		t.Fatalf("枚举失败: %v", err)
	}
	got := map[string]int{}
	for _, o := range opts {
		got[o.Name] = o.Count
	}
	if got["web"] != 3 {
		t.Fatalf("web 应为 3 台（old-1/old-2/new-1），实际 %d：%+v", got["web"], opts)
	}
	if got["prod"] != 2 || got["db"] != 1 {
		t.Fatalf("标签计数不对：%+v", got)
	}
	// 用得多的排前面
	if len(opts) == 0 || opts[0].Name != "web" {
		t.Fatalf("应按计数降序，实际首项 %+v", opts)
	}
}

// TestHostTagFilterMulti 多选标签过滤：逗号分隔、精确匹配、tags 数组元素也能命中。
func TestHostTagFilterMulti(t *testing.T) {
	setupLogDB(t)
	r := NewHostRepo()
	if _, err := store.DB.Exec(
		`INSERT INTO credentials (id,name,type,username,encrypted_secret) VALUES (1,'c','password','root',x'00')`); err != nil {
		t.Fatalf("造凭据失败: %v", err)
	}
	for _, h := range []struct{ name, ip, tag, tags string }{
		{"web-01", "10.0.0.1", "web", `["web","prod"]`},
		{"web2-01", "10.0.0.2", "web2", `["web2"]`},
		{"db-01", "10.0.0.3", "db", `["db"]`},
	} {
		if _, err := store.DB.Exec(
			`INSERT INTO hosts(name,ip,tag,tags,credential_id) VALUES(?,?,?,?,1)`,
			h.name, h.ip, h.tag, h.tags); err != nil {
			t.Fatalf("造主机失败: %v", err)
		}
	}

	list, total, err := r.List("web", "", "", "", "", "name", "asc", 1, 20)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	// 精确匹配：web 不能把 web2 带出来
	if total != 1 || len(list) != 1 || list[0].Name != "web-01" {
		t.Fatalf("单值过滤应为 1 台（精确匹配），实际 total=%d %+v", total, list)
	}

	list, total, err = r.List("web,db", "", "", "", "", "name", "asc", 1, 20)
	if err != nil {
		t.Fatalf("多值查询失败: %v", err)
	}
	if total != 2 {
		t.Fatalf("多选应命中 2 台（web-01/db-01），实际 %d：%+v", total, list)
	}
}

// TestHostKeywordSearchOR 全局关键字：名称 / IP / 巡检主机名 OR 匹配，且作用于全库（不是当前页）。
func TestHostKeywordSearchOR(t *testing.T) {
	setupLogDB(t)
	r := NewHostRepo()
	if _, err := store.DB.Exec(
		`INSERT INTO credentials (id,name,type,username,encrypted_secret) VALUES (1,'c','password','root',x'00')`); err != nil {
		t.Fatalf("造凭据失败: %v", err)
	}
	for _, h := range []struct{ name, ip, info string }{
		{"zcbus", "10.7.212.79", `{"hostname":"zcbus"}`},
		{"web-01", "192.168.1.10", `{"hostname":"web-01"}`},
		{"db-01", "10.0.0.5", `{"hostname":"mysql-primary"}`},
	} {
		if _, err := store.DB.Exec(
			`INSERT INTO hosts(name,ip,tag,tags,credential_id,info_json) VALUES(?,?,?,?,1,?)`,
			h.name, h.ip, "other", "[]", h.info); err != nil {
			t.Fatalf("造主机失败: %v", err)
		}
	}

	// 用 IP 搜到台账名是 zcbus 的那台
	list, total, err := r.List("", "", "", "", "10.7.212.79", "name", "asc", 1, 20)
	if err != nil {
		t.Fatalf("按 IP 关键字失败: %v", err)
	}
	if total != 1 || len(list) != 1 || list[0].Name != "zcbus" {
		t.Fatalf("IP 关键字应命中 zcbus，实际 total=%d %+v", total, list)
	}

	// 用巡检主机名命中（台账名不同）
	list, total, err = r.List("", "", "", "", "mysql-primary", "name", "asc", 1, 20)
	if err != nil {
		t.Fatalf("按巡检主机名失败: %v", err)
	}
	if total != 1 || list[0].Name != "db-01" {
		t.Fatalf("巡检主机名应命中 db-01，实际 total=%d %+v", total, list)
	}

	// 旧 keyword 误做成 AND 时，名称与 IP 同时 LIKE 同一串会 0 命中；OR 后应仍能按名称搜到
	list, total, err = r.List("", "", "", "", "zcbus", "name", "asc", 1, 20)
	if err != nil {
		t.Fatalf("按名称关键字失败: %v", err)
	}
	if total != 1 || list[0].IP != "10.7.212.79" {
		t.Fatalf("名称关键字应命中 10.7.212.79，实际 total=%d %+v", total, list)
	}
}
