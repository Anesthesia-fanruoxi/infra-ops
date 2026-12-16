package k8s

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestCleanContainerPath(t *testing.T) {
	cases := map[string]string{
		"":            "/",
		"/":           "/",
		"/etc/../app": "/app",
		"/var//log/":  "/var/log",
	}
	for in, want := range cases {
		got, err := cleanContainerPath(in)
		if err != nil || got != want {
			t.Fatalf("cleanContainerPath(%q)=%q,%v want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"etc/passwd", "/a\x00b"} {
		if _, err := cleanContainerPath(bad); err == nil {
			t.Fatalf("cleanContainerPath(%q) should fail", bad)
		}
	}
}

func TestParseFileList(t *testing.T) {
	var buf bytes.Buffer
	write := func(typ, size, mtime, mode, name string) {
		for _, f := range []string{typ, size, mtime, mode, name} {
			buf.WriteString(f)
			buf.WriteByte(0)
		}
	}
	write("f", "12", "1700000000", "644", "b.txt")
	write("d", "0", "1700000001", "755", "logs")
	write("l", "5", "1700000002", "777", "link")
	got := parseFileList(buf.Bytes(), "/app")
	if len(got) != 3 || got[0].Name != "logs" || got[0].Type != "d" || got[0].Path != "/app/logs" {
		t.Fatalf("unexpected list: %+v", got)
	}
	if got[1].Name != "b.txt" || got[1].Size != 12 || got[1].Mode != "644" || got[2].Type != "l" {
		t.Fatalf("unexpected entries: %+v", got)
	}
}

func TestTermSizeQueueKeepsLatest(t *testing.T) {
	q := newTermSizeQueue(80, 24)
	s := q.Next()
	if s == nil || s.Width != 80 || s.Height != 24 {
		t.Fatalf("initial size: %+v", s)
	}
	q.push(100, 30)
	q.push(120, 40)
	s = q.Next()
	if s == nil || s.Width != 120 || s.Height != 40 {
		t.Fatalf("latest size: %+v", s)
	}
	q.close()
	if q.Next() != nil {
		t.Fatal("closed queue should return nil")
	}
}

func TestExecInputValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := handler{}
	r := gin.New()
	r.POST("/api/k8s/:id/exec/input", wrap(h.execInput))
	r.POST("/api/k8s/:id/exec/resize", wrap(h.execResize))
	r.POST("/api/k8s/:id/files/write", wrap(h.fileWrite))
	call := func(path, body string) string {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w.Body.String()
	}
	if body := call("/api/k8s/1/exec/input", `{}`); !strings.Contains(body, `"code":400`) {
		t.Fatalf("missing input should fail: %s", body)
	}
	if body := call("/api/k8s/1/exec/resize", `{"session":"x","cols":0,"rows":0}`); !strings.Contains(body, `"code":400`) {
		t.Fatalf("invalid resize should fail: %s", body)
	}
	if body := call("/api/k8s/1/files/write", `{"ns":"../x","pod":"p","container":"c","path":"/a","content":"YQ=="}`); !strings.Contains(body, `"code":400`) {
		t.Fatalf("invalid ns should fail: %s", body)
	}
}

func TestExecSessionInputAndResize(t *testing.T) {
	id := "test-session-" + time.Now().Format("150405.000000")
	sess := &execSession{
		id:        id,
		clusterID: "1",
		input:     make(chan []byte, 4),
		size:      newTermSizeQueue(80, 24),
		done:      make(chan struct{}),
		createdAt: time.Now(),
	}
	if err := registerExecSession(sess); err != nil {
		t.Fatal(err)
	}
	defer func() {
		sess.close()
		dropExecSession(id)
	}()
	h := handler{}
	r := gin.New()
	r.POST("/api/k8s/:id/exec/input", wrap(h.execInput))
	r.POST("/api/k8s/:id/exec/resize", wrap(h.execResize))
	body, _ := json.Marshal(gin.H{"session": id, "data": "aGVsbG8="})
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/k8s/1/exec/input", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `"code":0`) {
		t.Fatalf("input failed: %s", w.Body.String())
	}
	select {
	case got := <-sess.input:
		if string(got) != "hello" {
			t.Fatalf("got %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("input not delivered")
	}
	// 集群不匹配必须拒绝
	w = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/k8s/2/exec/resize", strings.NewReader(`{"session":"`+id+`","cols":100,"rows":30}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `"code":400`) {
		t.Fatalf("cluster mismatch should fail: %s", w.Body.String())
	}
	if s := sess.size.Next(); s == nil || s.Width != 80 {
		t.Fatalf("size should stay 80, got %+v", s)
	}
}

func TestExecURLAndRestConfig(t *testing.T) {
	u, err := execURL("https://api.example.com:6443", "prod", "web-1", "app", []string{"/bin/sh"}, true)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/api/v1/namespaces/prod/pods/web-1/exec" || q.Get("container") != "app" || q.Get("tty") != "true" || q.Get("stdin") != "true" || q.Get("command") != "/bin/sh" {
		t.Fatalf("unexpected exec url: %s", u.String())
	}
	u2, _ := execURL("https://api.example.com:6443", "prod", "web-1", "app", []string{"/bin/sh", "-c", "ls"}, false)
	if q2 := u2.Query(); len(q2["command"]) != 3 || q2.Get("tty") != "false" {
		t.Fatalf("unexpected file exec url: %s", u2.String())
	}
	if _, err := execURL("http://insecure", "prod", "web-1", "app", []string{"/bin/sh"}, true); err == nil {
		t.Fatal("http server should be rejected")
	}
	v := connection{Server: "https://api.example.com:6443", Token: "t"}
	cfg, err := v.restConfig()
	if err != nil || cfg.Host != v.Server || cfg.BearerToken != "t" {
		t.Fatalf("restConfig: %+v %v", cfg, err)
	}
	bad := connection{Server: "https://api.example.com:6443", CA: "not-base64!"}
	if _, err := bad.restConfig(); err == nil {
		t.Fatal("invalid CA should fail")
	}
}

func TestLooksBinary(t *testing.T) {
	if looksBinary([]byte("hello 世界\n")) {
		t.Fatal("text should not be binary")
	}
	if !looksBinary([]byte("a\x00b")) {
		t.Fatal("NUL should be binary")
	}
	// 截断切在中文多字节字符中间时仍按文本处理
	text := []byte("hello " + string([]byte{0xe4, 0xb8, 0xad}))
	if looksBinary(text[:len(text)-1]) {
		t.Fatal("truncated UTF-8 tail should not be binary")
	}
	if !looksBinary([]byte{0xff, 0xfe, 0xfd, 0xfc}) {
		t.Fatal("invalid UTF-8 should be binary")
	}
}
