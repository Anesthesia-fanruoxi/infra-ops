package docs

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestDraftFlow 写 → 列（按更新时间倒序）→ 删，全程落在临时目录里。
func TestDraftFlow(t *testing.T) {
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	h := &Handler{}
	write := func(d Draft) {
		body, _ := json.Marshal(d)
		c, w := newCtx("POST", "/api/docs/drafts", string(body))
		h.SaveDraft(c)
		respData(t, w)
	}
	write(Draft{ID: "abcd1234-aaa", Name: "旧.txt", Kind: "text", Text: "old"})
	write(Draft{
		ID: "abcd1234-bbb", Name: "未命名-1", Kind: "text", Format: "plain",
		Text: "# 改过的内容", UpdatedAt: "",
	})

	c, w := newCtx("GET", "/api/docs/drafts", "")
	h.ListDrafts(c)
	data := respData(t, w)
	items, _ := data["items"].([]interface{})
	if len(items) != 2 {
		t.Fatalf("草稿条数 = %d，期望 2（body=%s）", len(items), w.Body.String())
	}
	// 后写的更新，应排在第一条
	first := items[0].(map[string]interface{})
	if first["id"].(string) != "abcd1234-bbb" || first["text"].(string) != "# 改过的内容" {
		t.Fatalf("首条草稿 = %v", first)
	}
	if first["name"].(string) != "未命名-1" || first["kind"].(string) != "text" {
		t.Fatalf("草稿元信息 = %v", first)
	}

	// 非法 id（路径穿越）必须被拒
	c, w = newCtx("POST", "/api/docs/drafts", `{"id":"../../x","kind":"text"}`)
	h.SaveDraft(c)
	var out struct {
		Code int `json:"code"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if out.Code == 0 {
		t.Fatal("非法草稿 id 不应写入成功")
	}

	// 删除后文件消失
	c, w = newCtx("DELETE", "/api/docs/drafts?id=abcd1234-bbb", "")
	h.DeleteDraft(c)
	respData(t, w)
	if _, err := os.Stat(filepath.Join(draftsDir, "abcd1234-bbb.json")); !os.IsNotExist(err) {
		t.Fatalf("删除后草稿仍在：%v", err)
	}
	// 重复删除按幂等成功处理
	c, w = newCtx("DELETE", "/api/docs/drafts?id=abcd1234-bbb", "")
	h.DeleteDraft(c)
	if w.Code == http.StatusOK {
		respData(t, w)
	}
}

// TestDraftRejectsBadKind 只接受能编辑的文本与表格，docx/pdf 不会产生草稿。
func TestDraftRejectsBadKind(t *testing.T) {
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	c, w := newCtx("POST", "/api/docs/drafts", `{"id":"abcd1234-ccc","kind":"pdf","path":"D:/a.pdf"}`)
	(&Handler{}).SaveDraft(c)
	var out struct {
		Code int `json:"code"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if out.Code == 0 {
		t.Fatal("pdf 草稿不应写入成功")
	}
}
