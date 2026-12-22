package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestTagPagination(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/team/demo/tags/list" {
			http.NotFound(w, r)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("last"))
		if page < 21 {
			w.Header().Set("Link", fmt.Sprintf(`</v2/team/demo/tags/list?n=1&last=%d>; rel="next"`, page+1))
		}
		fmt.Fprintf(w, `{"tags":["v%d"]}`, page)
	}))
	defer server.Close()
	client, err := newRegistryClient(server.URL, true, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tags, err := client.tagsAll(context.Background(), "team/demo")
	if err != nil || len(tags) != 22 || tags[21] != "v21" {
		t.Fatalf("tags=%v err=%v", tags, err)
	}
	if _, err := client.tagsAll(context.Background(), "missing"); err == nil {
		t.Fatal("expected registry error")
	}
}
