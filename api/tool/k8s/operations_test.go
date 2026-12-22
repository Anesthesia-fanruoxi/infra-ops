package k8s

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOperationPreconditionsAndPreview(t *testing.T) {
	cases := []struct {
		kind, action, value string
		reject              bool
	}{
		{"configmaps", "config", "new", false}, {"configmaps", "run", "", true},
		{"persistentvolumeclaims", "expand", "1Gi", true}, {"persistentvolumeclaims", "expand", "20Gi", false},
		{"jobs", "run", "demo-manual-123", false}, {"cronjobs", "run", "demo-manual-123", false},
		{"jobs", "suspend", "", false}, {"cronjobs", "suspend", "", false},
		{"pods", "evict", "worker", false}, {"pods", "evict", "another", true},
		{"services", "port", "-2", true}, {"services", "port", "8080", false}, {"services", "selector", "app", false},
		{"ingresses", "host", "app.example.org", false}, {"nodes", "cordon", "", false}, {"nodes", "taint", "", false}, {"nodes", "label", "", false},
		{"deployments", "pause", "", true}, {"statefulsets", "partition", "2", true},
	}
	for _, tc := range cases {
		t.Run(tc.kind+"_"+tc.action+"_"+tc.value, func(t *testing.T) {
			writes := make(chan bool, 4)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					w.Write([]byte(`{"metadata":{"uid":"abc","resourceVersion":"3","ownerReferences":[{"kind":"ReplicaSet","controller":true}]},"allowVolumeExpansion":true,"data":{"app":"old"},"spec":{"unschedulable":true,"nodeName":"worker","jobTemplate":{"spec":{"template":{}}},"selector":{},"ports":[{"port":80}],"rules":[{}],"storageClassName":"fast","resources":{"requests":{"storage":"5Gi"}},"updateStrategy":{"type":"RollingUpdate"}}}`))
					return
				}
				if strings.HasSuffix(r.URL.Path, "selfsubjectaccessreviews") {
					w.Write([]byte(`{"status":{"allowed":true}}`))
					return
				}
				if r.URL.Query().Get("dryRun") != "All" {
					t.Error("unexpected live write")
				}
				var data object
				if json.NewDecoder(r.Body).Decode(&data) != nil {
					t.Error("invalid payload")
				}
				switch tc.action {
				case "evict":
					if data["kind"] != "Eviction" || r.Method != "POST" {
						t.Error("eviction required")
					}
				case "run":
					if obj(data["spec"])["selector"] != nil || data["kind"] != "Job" {
						t.Error("invalid job")
					}
				default:
					if obj(data["metadata"])["resourceVersion"] != "3" {
						t.Error("missing version")
					}
				}
				writes <- true
				w.Write([]byte("{}"))
			}))
			defer server.Close()
			cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
			v := connection{Server: server.URL, CA: base64.StdEncoding.EncodeToString(cert)}
			in := operationInput{Kind: tc.kind, Name: "demo", Namespace: "default", UID: "abc", Key: "app", Value: tc.value, Preview: true, Effect: "NoSchedule", Version: "2"}
			if _, err := runOperation(context.Background(), v, tc.action, in); err == nil || len(writes) != 0 {
				t.Fatal("stale write allowed")
			}
			in.Version = "3"
			_, err := runOperation(context.Background(), v, tc.action, in)
			if (err != nil) != tc.reject || (len(writes) == 1) == tc.reject {
				t.Fatalf("writes=%d err=%v", len(writes), err)
			}
		})
	}
}
