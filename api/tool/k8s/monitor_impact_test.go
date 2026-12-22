package k8s

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestMonitorImpactGuards(t *testing.T) {
	m := newMonitorMock()
	m.extra = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/apis/metrics.k8s.io/v1beta1/nodes":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"node1"},"usage":{"cpu":"3900m","memory":"1Gi"}}]}`)
		case "/api/v1/pods":
			fmt.Fprint(w, `{"items":[]}`)
		case probeBase + "/persistentvolumeclaims":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"business"}}]}`)
		case "/apis/rbac.authorization.k8s.io/v1/rolebindings":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"other"},"roleRef":{"kind":"ClusterRole","name":"collector"}}]}`)
		default:
			return false
		}
		return true
	}
	v, s := monitorConn(t, m)
	defer s.Close()
	ctx := context.Background()
	nodes := []byte(`{"items":[{"metadata":{"name":"node1","labels":{"kubernetes.io/os":"linux"}},"status":{"conditions":[{"type":"Ready","status":"True"}],"allocatable":{"cpu":"4","memory":"8Gi"}}}]}`)
	p := v.installImpact(ctx, nodes, 8)
	if p["impact"] != "bad" || p["peak"] != 97.5 || p["status"] != "ok" {
		t.Fatal(p)
	}
	if _, e := v.removalImpact(ctx, []string{"Namespace/" + monitorNS}); e == nil || !strings.Contains(e.Error(), "business") {
		t.Fatal(e)
	}
	if _, e := v.removalImpact(ctx, []string{"ClusterRole/collector"}); e == nil || !strings.Contains(e.Error(), "other") {
		t.Fatal(e)
	}
}
