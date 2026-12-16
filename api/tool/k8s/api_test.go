package k8s

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"infra-ops/common/crypto"
	"infra-ops/store"
)

func TestCluster(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sample-token" {
			t.Error("missing token")
		}
		switch r.URL.Path {
		case "/api/v1/namespaces/dev/pods/p":
			body, _ := io.ReadAll(r.Body)
			if r.Method != "DELETE" || r.Header.Get("Content-Type") != "application/json" || !bytes.Contains(body, []byte(`"preconditions":{"uid":"pod-1"}`)) || bytes.Contains(body, []byte("gracePeriodSeconds")) {
				t.Error(string(body))
			}
			fmt.Fprint(w, `{}`)
		case "/api/v1/namespaces/default/pods", "/apis/metrics.k8s.io/v1beta1/namespaces/dev/pods", "/api/v1/namespaces/dev/persistentvolumeclaims":
			fmt.Fprint(w, `{"items":[]}`)
		case "/apis/apps/v1/namespaces/dev/replicasets", "/apis/apps/v1/namespaces/dev/controllerrevisions", "/api/v1/nodes", "/apis/metrics.k8s.io/v1beta1/nodes", "/apis/storage.k8s.io/v1/storageclasses", "/api/v1/persistentvolumeclaims", "/api/v1/namespaces/dev/events", "/api/v1/namespaces/dev/configmaps":
			fmt.Fprint(w, `{"items":[]}`)
		case "/api/v1/namespaces/dev/secrets":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"test","namespace":"dev","annotations":{"note":"hidden"}},"data":{"password":"hidden"}}]}`)
		case "/api/v1/pods", "/api/v1/events":
			want := map[string]string{"/api/v1/pods": "spec.nodeName=node-1", "/api/v1/events": "involvedObject.kind=Node,involvedObject.name=node-1"}
			if r.URL.Query().Get("fieldSelector") != want[r.URL.Path] {
				t.Error("missing node selector")
			}
			fmt.Fprint(w, `{"items":[]}`)
		case "/api/v1/nodes/node-1", "/apis/metrics.k8s.io/v1beta1/nodes/node-1":
			fmt.Fprint(w, `{"metadata":{"name":"node-1"}}`)
		case "/version":
			fmt.Fprint(w, `{"gitVersion":"v1.30"}`)
		case "/api/v1/namespaces/dev/pods/p/log":
			fmt.Fprint(w, "hello")
		case "/apis/apps/v1/namespaces/dev/deployments/web":
			b, _ := io.ReadAll(r.Body)
			if r.Method != "PATCH" || !bytes.Contains(b, []byte(`"resourceVersion":"42"`)) || (!bytes.Contains(b, []byte("restartedAt")) && !bytes.Contains(b, []byte(`"replicas":0`))) {
				t.Error(string(b))
			}
			fmt.Fprint(w, "{}")
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	if e := store.Open(filepath.Join(t.TempDir(), "test.db")); e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	if e := store.Migrate(); e != nil {
		t.Fatal(e)
	}
	key, _ := crypto.NewService(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	r := gin.New()
	Register(r.Group("/api/k8s"), key)
	send := func(method, path string, data any) string {
		t.Helper()
		b, _ := json.Marshal(data)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/api/k8s"+path, bytes.NewReader(b)))
		if !strings.Contains(w.Body.String(), `"code":0`) || strings.Contains(w.Body.String(), "sample-token") {
			t.Fatal(w.Body.String())
		}
		return w.Body.String()
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	config := fmt.Sprintf(`current-context: dev
contexts: [{name: dev, context: {cluster: c, user: u}}]
clusters: [{name: c, cluster: {server: "%s", certificate-authority-data: "%s"}}]
users: [{name: u, user: {token: sample-token}}]`, server.URL, base64.StdEncoding.EncodeToString(ca))
	send("POST", "", gin.H{"name": "test", "config": config})
	var out struct{ Data []cluster }
	if e := json.Unmarshal([]byte(send("GET", "", nil)), &out); e != nil || len(out.Data) != 1 {
		t.Fatal("list")
	}
	rev := "?rev=" + out.Data[0].Revision
	send("DELETE", "/1/pods/dev/p"+rev+"&uid=pod-1", nil)
	invalid := httptest.NewRecorder()
	r.ServeHTTP(invalid, httptest.NewRequest("DELETE", "/api/k8s/1/pods/dev/p"+rev, nil))
	if !strings.Contains(invalid.Body.String(), `"code":400`) {
		t.Fatal(invalid.Body.String())
	}
	stream := httptest.NewRecorder()
	r.ServeHTTP(stream, httptest.NewRequest("GET", "/api/k8s/1/logs/stream"+rev+"&ns=dev&name=p&container=app", nil))
	for _, part := range []string{"event: connected", "event: lines", "hello", "event: ended"} {
		if !strings.Contains(stream.Body.String(), part) {
			t.Fatal(stream.Body.String())
		}
	}
	if !strings.Contains(send("GET", "/1/logs"+rev+"&ns=dev&name=p&container=app", nil), "hello") {
		t.Error("logs")
	}
	for _, op := range []string{"scale", "restart"} {
		send("PATCH", "/1/deployments/dev/web/"+op+rev, gin.H{"version": "42", "replicas": 0})
	}
	send("GET", "/1/pods"+rev, nil)
	send("GET", "/1/podmetrics"+rev+"&ns=dev", nil)
	send("GET", "/1/persistentvolumeclaims"+rev+"&ns=dev", nil)
	for _, kind := range []string{"replicasets", "controllerrevisions", "nodes", "nodemetrics", "storageclasses", "clusterclaims", "events", "configmaps", "secrets"} {
		got := send("GET", "/1/"+kind+rev+"&ns=dev", nil)
		if kind == "secrets" && (strings.Contains(got, "hidden") || !strings.Contains(got, `"keyCount":1`)) {
			t.Fatal("Secret metadata filtering failed")
		}
	}
	for _, kind := range []string{"nodeinfo", "nodeusage", "nodepods", "nodeevents"} {
		send("GET", "/1/"+kind+rev+"&name=node-1", nil)
	}
	send("DELETE", "/1"+rev, nil)
}
