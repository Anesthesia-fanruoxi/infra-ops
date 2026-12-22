package host

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"infra-ops/common/resp"
)

func TestTerminalControl(t *testing.T) {
	var input bytes.Buffer
	var rows, cols int
	h := &Handler{}
	h.terminals.sessions = map[string]*terminal{"test": {
		hostID: 7, input: &input, resize: func(r, c int) error { rows, cols = r, c; return nil },
	}}
	router := gin.New()
	router.POST("/:id", h.TerminalControl)
	for _, tc := range []struct {
		path, body string
		code       int
	}{
		{"/8", `{"session":"test","data":"wrong"}`, resp.CodeNotFound},
		{"/7", `{"session":"expired","data":"wrong"}`, resp.CodeNotFound},
		{"/7", `{"session":"test","size":{"rows":0,"cols":80}}`, resp.CodeBadRequest},
		{"/7", `{"session":"test","data":"wrong","size":{"rows":24,"cols":80}}`, resp.CodeBadRequest},
		{"/7", `{"session":"test","size":{"rows":40,"cols":120}}`, 0},
		{"/7", `{"session":"test","data":"中文\u0003"}`, 0},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body)))
		var result resp.R
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Code != tc.code {
			t.Errorf("%s: %s", tc.body, w.Body.String())
		}
	}
	if input.String() != "中文\x03" || rows != 40 || cols != 120 {
		t.Fatalf("unexpected input %q or size %dx%d", input.String(), rows, cols)
	}
}

func TestTerminalOutputBinaryFrame(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	out := terminalOutput{w: c.Writer}
	if _, err := out.Write([]byte{0, 255, 10}); err != nil {
		t.Fatal(err)
	}
	if !w.Flushed || w.Body.String() != "event: output\ndata: \"AP8K\"\n\n" {
		t.Fatalf("unexpected frame %q", w.Body.String())
	}
}
