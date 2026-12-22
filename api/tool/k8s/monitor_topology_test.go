package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func objList(v any) []object {
	list, _ := v.([]object)
	return list
}

func TestTopologyViewIstioFlow(t *testing.T) {
	points := vmPoints(
		object{"metric": object{"panel": "podInfo", "namespace": "default", "pod": "web-1", "node": "node-a", "created_by_kind": "ReplicaSet", "created_by_name": "web-7f8"}, "value": "1"},
		object{"metric": object{"panel": "podInfo", "namespace": "default", "pod": "api-1", "node": "node-b", "created_by_kind": "ReplicaSet", "created_by_name": "api-5c6"}, "value": "1"},
		object{"metric": object{"panel": "podOwner", "namespace": "default", "pod": "web-1", "owner_kind": "ReplicaSet", "owner_name": "web-7f8"}, "value": "1"},
		object{"metric": object{"panel": "podOwner", "namespace": "default", "pod": "api-1", "owner_kind": "ReplicaSet", "owner_name": "api-5c6"}, "value": "1"},
		object{"metric": object{"panel": "rsOwner", "namespace": "default", "replicaset": "web-7f8", "owner_kind": "Deployment", "owner_name": "web"}, "value": "1"},
		object{"metric": object{"panel": "rsOwner", "namespace": "default", "replicaset": "api-5c6", "owner_kind": "Deployment", "owner_name": "api"}, "value": "1"},
		object{"metric": object{"panel": "nodes", "node": "node-a"}, "value": "1"},
		object{"metric": object{"panel": "nodes", "node": "node-b"}, "value": "1"},
		object{"metric": object{"panel": "podRx", "namespace": "default", "pod": "web-1"}, "value": "100"},
		object{"metric": object{"panel": "podTx", "namespace": "default", "pod": "web-1"}, "value": "200"},
		object{"metric": object{"panel": "podRx", "namespace": "default", "pod": "api-1"}, "value": "300"},
		object{"metric": object{"panel": "podTx", "namespace": "default", "pod": "api-1"}, "value": "400"},
		object{"metric": object{"panel": "istioReqSource", "source_workload_namespace": "default", "source_workload": "web", "destination_workload_namespace": "default", "destination_workload": "api", "response_code": "200", "request_protocol": "HTTP/1.1"}, "value": "12.5"},
		object{"metric": object{"panel": "istioReqSource", "source_workload_namespace": "default", "source_workload": "web", "destination_workload_namespace": "default", "destination_workload": "api", "response_code": "503", "request_protocol": "HTTP/1.1"}, "value": "1.5"},
		object{"metric": object{"panel": "istioTcp", "source_workload_namespace": "default", "source_workload": "web", "destination_workload_namespace": "default", "destination_workload": "api"}, "value": "4096"},
	)
	v, server := vmTestConn(t, func(q string) (int, string) {
		if !strings.Contains(q, `"podInfo"`) || !strings.Contains(q, "istio_requests_total") || !strings.Contains(q, "hubble_flows_processed_total") {
			t.Fatalf("unexpected query: %s", q)
		}
		return 200, resultJSON(points)
	}, nil)
	defer server.Close()

	raw, err := v.topologyView(context.Background(), testVMProxy)
	if err != nil {
		t.Fatal(err)
	}
	res := raw.(object)
	if res["mode"] != "flow" || res["flowSource"] != "istio" || res["flowUnit"] != "req/s" || res["notice"] != "" {
		t.Fatalf("res=%v", res)
	}
	edges := objList(res["edges"])
	if len(edges) != 1 {
		t.Fatalf("edges=%v", edges)
	}
	edge := obj(edges[0])
	if edge["source"] != "wl:default/web" || edge["target"] != "wl:default/api" || edge["errors"] != 1.5 || edge["bytes"] != 4096.0 {
		t.Fatalf("edge=%v", edge)
	}
	if edge["value"] != 14.0 || edge["protocol"] != "HTTP/1.1" || edge["kind"] != "HTTP" {
		t.Fatalf("edge=%v", edge)
	}
	nodes := objList(res["nodes"])
	if len(nodes) != 2 {
		t.Fatalf("nodes=%v", nodes)
	}
	byID := map[string]object{}
	for _, item := range nodes {
		n := obj(item)
		byID[str(n["id"])] = n
	}
	web := byID["wl:default/web"]
	if web["kind"] != "Deployment" || web["role"] != "workload" || web["pods"] != 1 || web["rxBps"] != 100.0 || web["txBps"] != 200.0 || web["flowValue"] != 14.0 {
		t.Fatalf("web=%v", web)
	}
	if nodeList, _ := web["nodeList"].([]string); len(nodeList) != 1 || nodeList[0] != "node-a" {
		t.Fatalf("web nodes=%v", web["nodeList"])
	}
	summary := obj(res["summary"])
	if summary["mode"] != "flow" || summary["workloads"] != 2 || summary["pods"] != 2 || summary["edges"] != 1 || summary["flowTotal"] != 14.0 {
		t.Fatalf("summary=%v", summary)
	}
}

func TestTopologyViewBasicFallback(t *testing.T) {
	points := vmPoints(
		object{"metric": object{"panel": "podInfo", "namespace": "default", "pod": "web-1", "node": "node-a"}, "value": "1"},
		object{"metric": object{"panel": "podInfo", "namespace": "default", "pod": "job-1", "node": "node-b"}, "value": "1"},
		object{"metric": object{"panel": "podOwner", "namespace": "default", "pod": "web-1", "owner_kind": "Deployment", "owner_name": "web"}, "value": "1"},
		object{"metric": object{"panel": "nodes", "node": "node-a"}, "value": "1"},
		object{"metric": object{"panel": "nodes", "node": "node-b"}, "value": "1"},
		object{"metric": object{"panel": "podRx", "namespace": "default", "pod": "web-1"}, "value": "1024"},
		object{"metric": object{"panel": "podTx", "namespace": "default", "pod": "web-1"}, "value": "2048"},
		object{"metric": object{"panel": "podRx", "namespace": "default", "pod": "job-1"}, "value": "512"},
		object{"metric": object{"panel": "podTx", "namespace": "default", "pod": "job-1"}, "value": "0"},
	)
	v, server := vmTestConn(t, func(q string) (int, string) { return 200, resultJSON(points) }, nil)
	defer server.Close()
	raw, err := v.topologyView(context.Background(), testVMProxy)
	if err != nil {
		t.Fatal(err)
	}
	res := raw.(object)
	if res["mode"] != "basic" || res["flowSource"] != "" || !strings.Contains(str(res["notice"]), "Istio") {
		t.Fatalf("res=%v", res)
	}
	edges := objList(res["edges"])
	if len(edges) != 2 {
		t.Fatalf("edges=%v", edges)
	}
	foundPlacement := false
	for _, item := range edges {
		e := obj(item)
		if e["source"] == "wl:default/web" && e["target"] == "k8s:node-a" && e["kind"] == "placement" && e["value"] == 3072.0 {
			foundPlacement = true
		}
	}
	if !foundPlacement {
		t.Fatalf("placement edge missing: %v", edges)
	}
	nodes := objList(res["nodes"])
	roles := map[string]int{}
	for _, item := range nodes {
		n := obj(item)
		roles[str(n["role"])]++
		if n["id"] == "wl:default/job-1" && n["kind"] != "Pod" {
			t.Fatalf("standalone pod kind=%v", n)
		}
	}
	if roles["workload"] != 2 || roles["node"] != 2 {
		t.Fatalf("roles=%v nodes=%v", roles, nodes)
	}
	summary := obj(res["summary"])
	if summary["mode"] != "basic" || summary["workloads"] != 2 || summary["pods"] != 2 || summary["rxBps"] != 1536.0 || summary["txBps"] != 2048.0 {
		t.Fatalf("summary=%v", summary)
	}
}

func TestTopologyViewCiliumHubbleNotice(t *testing.T) {
	cases := []struct {
		name    string
		metrics string
		want    string
	}{
		{name: "scrape missing", metrics: "flow:labelsContext=source_namespace,source_workload,destination_namespace,destination_workload", want: "升级 / 修复套件"},
		{name: "context missing", metrics: "flow", want: "source/destination 上下文"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := json.Marshal(object{"data": object{"enable-hubble": "true", "hubble-metrics": tc.metrics}})
			v, server := vmTestConn(t, func(q string) (int, string) {
				return 200, resultJSON(vmPoints(object{"metric": object{"panel": "podInfo", "namespace": "default", "pod": "web-1", "node": "node-a"}, "value": "1"}))
			}, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/api/v1/namespaces/kube-system/configmaps/cilium-config" {
					w.Header().Set("Content-Type", "application/json")
					w.Write(cfg)
					return true
				}
				return false
			})
			defer server.Close()
			raw, err := v.topologyView(context.Background(), testVMProxy)
			if err != nil {
				t.Fatal(err)
			}
			res := raw.(object)
			if res["mode"] != "basic" || !strings.Contains(str(res["notice"]), tc.want) {
				t.Fatalf("notice=%v want %s", res["notice"], tc.want)
			}
		})
	}
}

func TestTopologyViewHubbleExternalFlow(t *testing.T) {
	points := vmPoints(
		object{"metric": object{"panel": "hubbleFlows", "source": "shop/frontend", "destination": "shop/cart", "protocol": "TCP", "verdict": "FORWARDED"}, "value": "7.5"},
		object{"metric": object{"panel": "hubbleFlows", "source": "shop/frontend", "destination": "reserved:world", "protocol": "TCP", "verdict": "FORWARDED"}, "value": "2.5"},
		object{"metric": object{"panel": "hubbleFlows", "source": "shop/cart", "destination": "shop/cart", "protocol": "TCP", "verdict": "FORWARDED"}, "value": "9"},
	)
	v, server := vmTestConn(t, func(q string) (int, string) { return 200, resultJSON(points) }, nil)
	defer server.Close()
	raw, err := v.topologyView(context.Background(), testVMProxy)
	if err != nil {
		t.Fatal(err)
	}
	res := raw.(object)
	if res["mode"] != "flow" || res["flowSource"] != "hubble" || res["flowUnit"] != "flows/s" || res["flowLabel"] != "Cilium Hubble 流量" {
		t.Fatalf("res=%v", res)
	}
	edges := objList(res["edges"])
	if len(edges) != 2 {
		t.Fatalf("edges=%v", edges)
	}
	byTarget := map[string]object{}
	for _, item := range edges {
		e := obj(item)
		byTarget[str(e["target"])] = e
	}
	if byTarget["flow:shop/cart"]["value"] != 7.5 || byTarget["flow:shop/cart"]["protocol"] != "TCP" {
		t.Fatalf("internal edge=%v", byTarget)
	}
	external := byTarget["flow:外部网络"]
	if external == nil || external["value"] != 2.5 {
		t.Fatalf("external edge=%v", byTarget)
	}
	externalNode := object{}
	for _, item := range objList(res["nodes"]) {
		n := obj(item)
		if n["id"] == "flow:外部网络" {
			externalNode = n
		}
	}
	if externalNode["role"] != "external" || externalNode["external"] != true || externalNode["name"] != "外部网络" {
		t.Fatalf("external node=%v", externalNode)
	}
	summary := obj(res["summary"])
	if summary["edges"] != 2 || summary["entities"] != 3 || summary["flowTotal"] != 10.0 {
		t.Fatalf("summary=%v", summary)
	}
}
