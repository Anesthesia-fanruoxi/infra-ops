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
	var imageCalls []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sample-token" {
			t.Error("missing token")
		}
		if r.URL.Query().Get("watch") == "true" {
			if r.URL.Path == "/api/v1/namespaces/dev/secrets" {
				fmt.Fprintln(w, `{"type":"MODIFIED","object":{"data":{"private":"hidden"}}}`)
				return
			}
			if r.URL.Path != "/api/v1/namespaces/dev/pods" || r.URL.Query().Get("resourceVersion") != "42" {
				t.Error(r.URL)
			}
			fmt.Fprintln(w, `{"type":"MODIFIED","object":{"metadata":{"uid":"pod-1","namespace":"dev"}}}`)
			return
		}
		switch r.URL.Path {
		case suiteVMPath:
			fmt.Fprint(w, `{"metadata":{"name":"vmsingle","namespace":"infra-ops-addons","labels":{"app.kubernetes.io/managed-by":"infra-ops"},"annotations":{"infra-ops.io/manifest":"test"}},"spec":{"selector":{"app":"vmsingle","app.kubernetes.io/part-of":"infra-ops-monitor"},"ports":[{"port":8428}]}}`)
		case "/api/v1/namespaces/infra-ops-addons/services/http:vmsingle:8428/proxy/api/v1/query_range":
			if !strings.Contains(r.URL.Query().Get("query"), `namespace="dev",pod="demo"`) || r.URL.Query().Get("step") != "30" {
				t.Error(r.URL)
			}
			fmt.Fprint(w, `{"status":"success","data":{"result":[{"metric":{"container":"app"},"values":[[100,"123"]]}]}}`)

		case "/api/v1/namespaces/dev/pods/p":
			body, _ := io.ReadAll(r.Body)
			if r.Method != "DELETE" || r.Header.Get("Content-Type") != "application/json" || !bytes.Contains(body, []byte(`"preconditions":{"uid":"pod-1"}`)) || bytes.Contains(body, []byte("gracePeriodSeconds")) {
				t.Error(string(body))
			}
			fmt.Fprint(w, `{}`)
		case "/api/v1/namespaces/default/pods", "/apis/metrics.k8s.io/v1beta1/namespaces/dev/pods", "/api/v1/namespaces/dev/persistentvolumeclaims":
			fmt.Fprint(w, `{"items":[]}`)
		case "/apis/apps/v1/namespaces/dev/replicasets":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"web-abc","annotations":{"deployment.kubernetes.io/revision":"3"},"ownerReferences":[{"uid":"dep-1","controller":true}]},"spec":{"template":{"metadata":{"labels":{"app":"web","pod-template-hash":"abc"}},"spec":{"containers":[{"name":"app","image":"nginx:1.25"}]}}}}]}`)
		case "/apis/apps/v1/namespaces/dev/controllerrevisions":
			fmt.Fprint(w, `{"items":[{"metadata":{"ownerReferences":[{"uid":"sts-1","controller":true}]},"revision":2,"data":{"spec":{"template":{"metadata":{"labels":{"app":"db"}},"spec":{"containers":[{"name":"db","image":"postgres:16"}]}}}}}]}`)
		case "/api/v1/nodes", "/apis/metrics.k8s.io/v1beta1/nodes", "/apis/storage.k8s.io/v1/storageclasses", "/api/v1/persistentvolumeclaims", "/api/v1/namespaces/dev/events", "/api/v1/namespaces/dev/configmaps":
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
			if r.Method == "GET" {
				fmt.Fprint(w, `{"metadata":{"name":"web","uid":"dep-1","resourceVersion":"42"}}`)
				return
			}
			b, _ := io.ReadAll(r.Body)
			if r.Method != "PATCH" || (r.Header.Get("Content-Type") != "application/json-patch+json" && !bytes.Contains(b, []byte(`"resourceVersion":"42"`))) {
				t.Error(string(b))
			}
			switch {
			case r.Header.Get("Content-Type") == "application/json-patch+json":
				var ops []map[string]string
				if json.Unmarshal(b, &ops) != nil || len(ops) != 5 || ops[0]["value"] != "dep-1" || ops[1]["value"] != "42" || ops[2]["value"] != "app" || ops[3]["value"] != "demo:v1" || ops[4]["path"] != "/spec/template/spec/initContainers/1/image" || ops[4]["op"] != "replace" || ops[4]["value"] != "registry.local:5000/team/app:v2" {
					t.Error(string(b))
				}
				imageCalls = append(imageCalls, r.URL.Query().Get("dryRun"))
			case bytes.Contains(b, []byte("restartedAt")), bytes.Contains(b, []byte(`"replicas":0`)):
			case bytes.Contains(b, []byte(`"template"`)):
				if bytes.Contains(b, []byte("pod-template-hash")) || !bytes.Contains(b, []byte("nginx:1.25")) {
					t.Error("rollback template: " + string(b))
				}
			default:
				t.Error(string(b))
			}
			fmt.Fprint(w, "{}")
		case "/apis/apps/v1/namespaces/dev/statefulsets/sts":
			if r.Method == "GET" {
				fmt.Fprint(w, `{"metadata":{"name":"sts","uid":"sts-1","resourceVersion":"7"}}`)
				return
			}
			b, _ := io.ReadAll(r.Body)
			if r.Method != "PATCH" || !bytes.Contains(b, []byte(`"resourceVersion":"7"`)) || !bytes.Contains(b, []byte("postgres:16")) {
				t.Error("rollback sts: " + string(b))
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
	history := send("GET", "/1/vmhistory"+rev+"&ns=dev&name=demo&minutes=60", nil)
	for _, key := range []string{`"found":true`, `"cpu"`, `"memory"`, `"container":"app"`} {
		if !strings.Contains(history, key) {
			t.Fatal(history)
		}
	}
	secretWatch := httptest.NewRecorder()
	r.ServeHTTP(secretWatch, httptest.NewRequest("GET", "/api/k8s/1/watch/stream"+rev+"&ns=dev&resource=secrets&rv=42", nil))
	if !strings.Contains(secretWatch.Body.String(), "event: invalidate") || strings.Contains(secretWatch.Body.String(), "hidden") {
		t.Fatal("unsafe secret stream")
	}
	watch := httptest.NewRecorder()
	r.ServeHTTP(watch, httptest.NewRequest("GET", "/api/k8s/1/watch/stream"+rev+"&ns=dev&resource=pods&rv=42", nil))
	for _, part := range []string{"event: connected", "event: delta", "MODIFIED", "pod-1", "event: ended"} {
		if !strings.Contains(watch.Body.String(), part) {
			t.Fatal(watch.Body.String())
		}
	}
	if runtimePath("podmetrics", "dev", "", "42") != "" || runtimePath("pods", "../dev", "", "42") != "" {
		t.Fatal("invalid watch accepted")
	}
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
	for _, preview := range []bool{true, false} {
		send("PATCH", "/1/deployments/dev/web/image"+rev, gin.H{"uid": "dep-1", "version": "42", "field": "initContainers", "index": 1, "container": "app", "previous": "demo:v1", "image": "registry.local:5000/team/app:v2", "preview": preview})
	}
	if len(imageCalls) != 2 || imageCalls[0] != "All" || imageCalls[1] != "" {
		t.Fatal(imageCalls)
	}
	for _, op := range []string{"scale", "restart"} {
		send("PATCH", "/1/deployments/dev/web/"+op+rev, gin.H{"version": "42", "replicas": 0})
	}
	send("PATCH", "/1/deployments/dev/web/rollback"+rev, gin.H{"version": "42", "revision": 3})
	send("PATCH", "/1/statefulsets/dev/sts/rollback"+rev, gin.H{"version": "7", "revision": 2})
	send("GET", "/1/pods"+rev, nil)
	send("GET", "/1/podmetrics"+rev+"&ns=dev", nil)
	send("GET", "/1/persistentvolumeclaims"+rev+"&ns=dev", nil)
	for _, kind := range []string{"replicasets", "controllerrevisions", "nodes", "nodemetrics", "storageclasses", "clusterclaims", "events", "configmaps", "secrets"} {
		got := send("GET", "/1/"+kind+rev+"&ns=dev", nil)
		if kind == "secrets" && (strings.Contains(got, "annotations") || !strings.Contains(got, `"password":"hidden"`) || !strings.Contains(got, `"keyCount":1`)) {
			t.Fatal("Secret payload parsing failed")
		}
	}
	for _, kind := range []string{"nodeinfo", "nodeusage", "nodepods", "nodeevents"} {
		send("GET", "/1/"+kind+rev+"&name=node-1", nil)
	}
	send("DELETE", "/1"+rev, nil)
}

func TestMenuWatchScope(t *testing.T) {
	for key, want := range map[string]string{
		"nodes":          "/api/v1/nodes?",
		"clusterclaims":  "/api/v1/persistentvolumeclaims?",
		"storageclasses": "/apis/storage.k8s.io/v1/storageclasses?",
		"nodepods":       "fieldSelector=spec.nodeName%3Dnode-1",
		"nodeevents":     "fieldSelector=involvedObject.kind%3DNode%2CinvolvedObject.name%3Dnode-1",
	} {
		if path := runtimePath(key, "", "node-1", "12"); !strings.Contains(path, want) {
			t.Errorf("%s: %s", key, path)
		}
	}
	for _, key := range []string{"deployments", "statefulsets", "daemonsets", "jobs", "cronjobs", "configmaps", "secrets", "services", "ingresses", "persistentvolumeclaims", "pods", "events"} {
		if path := runtimePath(key, "dev", "", "12"); !strings.Contains(path, "/namespaces/dev/"+key+"?") || strings.Contains(path, "fieldSelector") {
			t.Errorf("%s: %s", key, path)
		}
		if runtimePath(key, "", "", "12") != "" {
			t.Errorf("missing namespace: %s", key)
		}
	}
}
