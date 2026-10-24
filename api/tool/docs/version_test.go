package docs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// newCtx 造一个最小的 gin 上下文（body 为空则不设 Content-Type）。
func newCtx(method, target, body string) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	c.Request = req
	return c, w
}

func respData(t *testing.T, w *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var out struct {
		Code int                    `json:"code"`
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON：%s", w.Body.String())
	}
	if out.Code != 0 {
		t.Fatalf("响应码 = %d，body=%s", out.Code, w.Body.String())
	}
	return out.Data
}

// TestSessionDirRejectsTraversal 会话 ID 会拼进路径，必须挡住穿越与非法字符。
func TestSessionDirRejectsTraversal(t *testing.T) {
	bad := []string{"", "abc", "../../etc", "abcd1234/../../x", "ABCD1234-abc", "abcd_1234-abc", "abcd.1234-abc"}
	for _, s := range bad {
		if _, err := sessionDir(s); err == nil {
			t.Fatalf("%q 应被拒绝", s)
		}
	}
	good := []string{"abcd1234-abc", "m3k9x2-7f4a1c"}
	for _, s := range good {
		if _, err := sessionDir(s); err != nil {
			t.Fatalf("%q 应通过：%v", s, err)
		}
	}
}

// TestSnapshotFlow 写 → 列 → 读 → 删，全程落在临时目录里。
func TestSnapshotFlow(t *testing.T) {
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	const session = "abcd1234-xyz"
	h := &Handler{}

	// 1) 写两份（模拟 open + 一次 AI 改写前）
	for _, in := range []struct{ content, reason string }{
		{"# v1 原文", "open"},
		{"# v2 改写后", "ai-rewrite"},
	} {
		body, _ := json.Marshal(snapReq{Session: session, Path: "D:/手册.md", Content: in.content, Reason: in.reason})
		c, w := newCtx("POST", "/api/docs/snapshot", string(body))
		h.Snapshot(c)
		respData(t, w)
	}

	// 2) 列：两条，序号递增，扩展名跟随原文（.md）
	c, w := newCtx("GET", "/api/docs/snapshots?session="+session, "")
	h.Snapshots(c)
	data := respData(t, w)
	items, _ := data["items"].([]interface{})
	if len(items) != 2 {
		t.Fatalf("快照条数 = %d，期望 2（body=%s）", len(items), w.Body.String())
	}
	first := items[0].(map[string]interface{})
	if first["seq"].(float64) != 1 || !strings.HasSuffix(first["name"].(string), ".md") {
		t.Fatalf("第一条快照 = %v", first)
	}

	// 3) 读：内容与写入一致
	name := first["name"].(string)
	c, w = newCtx("GET", "/api/docs/snapshot?session="+session+"&name="+name, "")
	h.SnapshotContent(c)
	if got := respData(t, w)["content"].(string); got != "# v1 原文" {
		t.Fatalf("读回内容 = %q", got)
	}

	// 4) 非法文件名（穿越）必须被拒
	c, w = newCtx("GET", "/api/docs/snapshot?session="+session+"&name=../../x.md", "")
	h.SnapshotContent(c)
	if w.Code == http.StatusOK {
		var out struct {
			Code int `json:"code"`
		}
		json.Unmarshal(w.Body.Bytes(), &out)
		if out.Code == 0 {
			t.Fatal("非法快照名不应成功")
		}
	}

	// 5) 删：目录整个消失
	dir := filepath.Join(knowledgeDir, session)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("快照目录应存在：%v", err)
	}
	c, w = newCtx("DELETE", "/api/docs/snapshots?session="+session, "")
	h.DropSnapshots(c)
	respData(t, w)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("删除后目录仍在：%v", err)
	}
}
