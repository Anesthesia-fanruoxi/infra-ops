package k8s

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrepareMonitorNamespace(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(map[bool]string{false: "ok", true: "denied"}[denied], func(t *testing.T) {
			m := newMonitorMock()
			checked := false
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/deployments") && r.Method == "POST" {
					if r.URL.Query().Get("dryRun") != "All" || m.objects[probeBase] == nil {
						t.Error("unexpected deployment write or missing namespace")
					}
					checked = true
					if denied {
						w.WriteHeader(403)
						return
					}
				}
				m.handler(w, r)
			}))
			defer server.Close()
			ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
			v := connection{Server: server.URL, Token: "test", CA: ca}
			opts := monitorApplyOptions{StorageClass: "test"}
			err := v.prepareMonitorNamespace(context.Background(), opts)
			if !checked {
				t.Fatalf("namespace admission check missing: %v", err)
			}
			if denied && err == nil {
				t.Fatal("admission denial ignored")
			}
			if !denied && err != nil {
				t.Fatal(err)
			}
		})
	}
}
