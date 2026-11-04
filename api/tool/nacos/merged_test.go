package nacos

import (
	"fmt"
	"testing"

	"infra-ops/model"
)

// TestMergeConfigItems 合并视图的核心：并集 + 每条的 same / diff / partial 判定。
func TestMergeConfigItems(t *testing.T) {
	nss := []string{"a-1", "a-2"}
	per := map[string][]model.NacosConfigItem{
		"a-1": {
			{DataID: "same.yaml", Group: "G", MD5: "111", Type: "yaml"},
			{DataID: "diff.yaml", Group: "G", MD5: "aaa"},
			{DataID: "only-a.yaml", Group: "G", MD5: "111"},
		},
		"a-2": {
			{DataID: "same.yaml", Group: "G", MD5: "111", Type: "yaml"},
			{DataID: "diff.yaml", Group: "G", MD5: "aab"},
			{DataID: "only-b.yaml", Group: "G", MD5: "222"},
		},
	}
	got := mergeConfigItems(nss, per)
	if len(got) != 4 {
		t.Fatalf("并集应有 4 条，实际 %d", len(got))
	}
	want := map[string]string{
		"same.yaml":   "same",
		"diff.yaml":   "diff",
		"only-a.yaml": "partial",
		"only-b.yaml": "partial",
	}
	for _, it := range got {
		if got, exp := it.State, want[it.DataID]; got != exp {
			t.Fatalf("%s 状态应为 %s，实际 %s", it.DataID, exp, got)
		}
		if len(it.Sources) != len(nss) {
			t.Fatalf("%s 的 sources 应覆盖每一侧，实际 %d", it.DataID, len(it.Sources))
		}
	}
	// 只有一侧存在的配置，另一侧必须显式标成 exists=false
	for _, it := range got {
		if it.DataID != "only-a.yaml" {
			continue
		}
		if it.Sources[0].Exists != true || it.Sources[1].Exists != false {
			t.Fatalf("only-a.yaml 的 sides 标记反了: %+v", it.Sources)
		}
	}
	// 排序稳定：按 dataId 升序
	for i := 1; i < len(got); i++ {
		if got[i-1].DataID > got[i].DataID {
			t.Fatalf("结果未按 dataId 排序: %s 在 %s 之前", got[i-1].DataID, got[i].DataID)
		}
	}
}

// TestMergeStateSources 三侧以内的一致判定，包含 public（空 ID）参与合并的情况。
func TestMergeStateSources(t *testing.T) {
	cases := []struct {
		name string
		in   []mergedSource
		want string
	}{
		{"全一致", []mergedSource{{Exists: true, MD5: "x"}, {Exists: true, MD5: "x"}}, "same"},
		{"内容不同", []mergedSource{{Exists: true, MD5: "x"}, {Exists: true, MD5: "y"}}, "diff"},
		{"缺一份", []mergedSource{{Exists: true, MD5: "x"}, {Exists: false}}, "partial"},
		{"三侧两同", []mergedSource{{Exists: true, MD5: "x"}, {Exists: true, MD5: "y"}, {Exists: true, MD5: "x"}}, "diff"},
		// 列表接口不回 md5 时（Nacos 2.3.2 实测 pageItems.md5 为 null），空串不能当"一致"
		{"两侧都没有 md5", []mergedSource{{Exists: true}, {Exists: true}}, "unknown"},
		{"一侧没有 md5", []mergedSource{{Exists: true, MD5: "x"}, {Exists: true}}, "unknown"},
		{"已知不同优先于读不到", []mergedSource{{Exists: true, MD5: "x"}, {Exists: true, MD5: "y"}, {Exists: true}}, "diff"},
	}
	for _, c := range cases {
		if got := mergeState(c.in); got != c.want {
			t.Fatalf("%s：期望 %s，实际 %s", c.name, c.want, got)
		}
	}
}

// TestMD5Hex 口径必须与 Nacos 一致：正文 UTF-8 的 MD5 小写十六进制。
func TestMD5Hex(t *testing.T) {
	if got := md5Hex("hello"); got != "5d41402abc4b2a76b9719d911017c592" {
		t.Fatalf("md5Hex 口径不对: %s", got)
	}
	if md5Hex("a") == md5Hex("a\n") {
		t.Fatal("末尾换行必须影响 md5，否则尾随换行的差异会被漏掉")
	}
}

// TestParseMergedNamespaces 合并参数：去重、拆逗号、限个数；public 的空 ID 不能被丢掉。
func TestParseMergedNamespaces(t *testing.T) {
	if got := parseMergedNamespaces([]string{"a-1,a-2", "a-1"}); len(got) != 2 {
		t.Fatalf("应去重成 2 个，实际 %v", got)
	}
	if got := parseMergedNamespaces([]string{"a-1,"}); len(got) != 2 || got[1] != "" {
		t.Fatalf("public（空 ID）应保留：%v", got)
	}
	many := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		many = append(many, fmt.Sprintf("ns-%d", i))
	}
	if got := parseMergedNamespaces(many); len(got) != mergeMaxNamespaces {
		t.Fatalf("应限制在 %d 个，实际 %d", mergeMaxNamespaces, len(got))
	}
}
