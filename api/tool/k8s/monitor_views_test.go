package k8s

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testVMProxy = "/api/v1/namespaces/" + monitorNS + "/services/http:vmsingle:8428/proxy/api/v1/query_range"

func vmPoints(pts ...object) []object {
	out := make([]object, 0, len(pts))
	for _, p := range pts {
		metric := obj(p["metric"])
		val := p["value"]
		out = append(out, object{"metric": metric, "value": []any{1700000000, fmt.Sprint(val)}})
	}
	return out
}

func resultJSON(points []object) string {
	b, _ := json.Marshal(object{"status": "success", "data": object{"result": points}})
	return string(b)
}

func vmTestConn(t *testing.T, query func(q string) (int, string), extra func(w http.ResponseWriter, r *http.Request) bool) (connection, *httptest.Server) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/api/v1/query") {
			code, body := query(r.URL.Query().Get("query"))
			w.WriteHeader(code)
			fmt.Fprint(w, body)
			return
		}
		if extra != nil && extra(w, r) {
			return
		}
		http.NotFound(w, r)
	}))
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	return connection{Server: server.URL, Token: "token", CA: ca}, server
}

func TestVMQueryHelpersAndPartialPanels(t *testing.T) {
	if got := chooseStep(15 * 60); got != 15 {
		t.Fatal("step 15m", got)
	}
	if got := chooseStep(60 * 60); got != 30 {
		t.Fatal("step 1h", got)
	}
	if got := chooseStep(24 * 3600); got != 300 {
		t.Fatal("step 24h", got)
	}
	if got := chooseStep(7 * 24 * 3600); got != 1200 {
		t.Fatal("step 7d", got)
	}
	for input, want := range map[string]string{
		"parse error: unexpected token": "PromQL 表达式语法错误",
		"context deadline exceeded":     "监控查询超时",
		"unknown function foo":          "指标或函数不存在",
		"":                              "监控查询失败",
	} {
		if got := queryErrorText(input); !strings.Contains(got, want) {
			t.Fatalf("queryErrorText(%q)=%q want %q", input, got, want)
		}
	}
	badSamples := []vmSample{
		{Value: []json.RawMessage{json.RawMessage(`1`), json.RawMessage(`"NaN"`)}},
		{Value: []json.RawMessage{json.RawMessage(`1`), json.RawMessage(`"+Inf"`)}},
		{Value: []json.RawMessage{json.RawMessage(`1`), json.RawMessage(`"abc"`)}},
		{Value: []json.RawMessage{json.RawMessage(`1`)}},
	}
	for _, s := range badSamples {
		if _, ok := s.value(); ok {
			t.Fatalf("非有限样本不应有效：%+v", s)
		}
	}
	zero := vmSample{Value: []json.RawMessage{json.RawMessage(`1`), json.RawMessage(`"0"`)}}
	if v, ok := zero.value(); !ok || v != 0 {
		t.Fatal("0 必须作为有效值保留")
	}
	neg := vmSample{Value: []json.RawMessage{json.RawMessage(`1`), json.RawMessage(`"-2.5"`)}}
	if v, ok := neg.value(); !ok || v != -2.5 {
		t.Fatal("负值应保留")
	}

	// 合并查询失败时逐项回退：单个指标错误不能拖垮其他面板
	v, server := vmTestConn(t, func(q string) (int, string) {
		if strings.Contains(q, " or ") {
			return 200, `{"status":"error","error":"parse error: unexpected or"}`
		}
		if strings.Contains(q, "bad_expr") {
			return 200, `{"status":"error","error":"parse error: bad_expr"}`
		}
		return 200, resultJSON(vmPoints(object{"metric": object{"panel": "b"}, "value": "7.5"}))
	}, nil)
	defer server.Close()
	panels, warnings := v.runPanels(context.Background(), "/proxy/api/v1/query_range", []namedExpr{{"a", "bad_expr"}, {"b", "good_expr"}})
	if len(panels["b"]) != 1 || panels["b"][0].Value != 7.5 || !panels["b"][0].Valid {
		t.Fatalf("可用的面板数据应保留：%+v", panels)
	}
	if len(panels["a"]) != 0 || len(warnings) != 1 || !strings.Contains(warnings[0], "a 查询失败") || !strings.Contains(warnings[0], "PromQL 表达式语法错误") {
		t.Fatalf("失败面板应产生可读 warning：%+v %v", panels, warnings)
	}
}

func TestPVCViewStatsAndMissingReasons(t *testing.T) {
	const GiB = 1073741824
	points := vmPoints(
		object{"metric": object{"panel": "pvcInfo", "namespace": "default", "persistentvolumeclaim": "data", "storageclass": "fast", "volumename": "pv-data"}, "value": "1"},
		object{"metric": object{"panel": "pvcPhase", "namespace": "default", "persistentvolumeclaim": "data", "phase": "Bound"}, "value": "1"},
		object{"metric": object{"panel": "pvcRequested", "namespace": "default", "persistentvolumeclaim": "data"}, "value": fmt.Sprint(5 * GiB)},
		object{"metric": object{"panel": "volCap", "namespace": "default", "persistentvolumeclaim": "data"}, "value": fmt.Sprint(5 * GiB)},
		object{"metric": object{"panel": "volUsed", "namespace": "default", "persistentvolumeclaim": "data"}, "value": fmt.Sprint(GiB)},
		object{"metric": object{"panel": "volAvail", "namespace": "default", "persistentvolumeclaim": "data"}, "value": fmt.Sprint(4 * GiB)},
		object{"metric": object{"panel": "volInodes", "namespace": "default", "persistentvolumeclaim": "data"}, "value": "1000"},
		object{"metric": object{"panel": "volInodesUsed", "namespace": "default", "persistentvolumeclaim": "data"}, "value": "250"},
		object{"metric": object{"panel": "pvcPod", "namespace": "default", "persistentvolumeclaim": "data", "pod": "demo-0", "node": "node-a"}, "value": "1"},
		// 已绑定但没有任何 Pod 挂载 / 没有 volume stats
		object{"metric": object{"panel": "pvcInfo", "namespace": "default", "persistentvolumeclaim": "unmounted", "storageclass": "fast", "volumename": "pv-u"}, "value": "1"},
		object{"metric": object{"panel": "pvcPhase", "namespace": "default", "persistentvolumeclaim": "unmounted", "phase": "Bound"}, "value": "1"},
		object{"metric": object{"panel": "pvcRequested", "namespace": "default", "persistentvolumeclaim": "unmounted"}, "value": fmt.Sprint(2 * GiB)},
		// Pending PVC
		object{"metric": object{"panel": "pvcPhase", "namespace": "default", "persistentvolumeclaim": "pending", "phase": "Pending"}, "value": "1"},
	)
	apiPVCs := map[string]any{
		"items": []any{
			object{"metadata": object{"name": "legacy", "namespace": "default"}, "spec": object{"storageClassName": "legacy-sc", "volumeName": "pv-legacy", "resources": object{"requests": object{"storage": "1Gi"}}}, "status": object{"phase": "Pending"}},
		},
	}
	pvcRaw, _ := json.Marshal(apiPVCs)
	v, server := vmTestConn(t,
		func(q string) (int, string) {
			if !strings.Contains(q, `"panel"`) && !strings.Contains(q, "label_set(") {
				t.Fatalf("意外的查询：%s", q)
			}
			return 200, resultJSON(points)
		},
		func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/api/v1/persistentvolumeclaims" {
				w.Header().Set("Content-Type", "application/json")
				w.Write(pvcRaw)
				return true
			}
			return false
		})
	defer server.Close()
	res, err := v.pvcView(context.Background(), testVMProxy)
	if err != nil {
		t.Fatal(err)
	}
	rows := res.(object)["pvcs"].([]object)
	byName := map[string]object{}
	for _, row := range rows {
		byName[str(row["name"])] = row
	}
	if len(rows) != 4 || byName["data"] == nil || byName["unmounted"] == nil || byName["pending"] == nil || byName["legacy"] == nil {
		t.Fatalf("PVC 行不完整：%+v", rows)
	}
	data := byName["data"]
	if data["statsAvailable"] != true || math.Abs(data["usedPct"].(float64)-20) > 0.001 || math.Abs(data["inodePct"].(float64)-25) > 0.001 {
		t.Fatalf("PVC 统计计算错误：%+v", data)
	}
	if data["storageClass"] != "fast" || data["volumeName"] != "pv-data" {
		t.Fatalf("PVC 元数据未合并：%+v", data)
	}
	if pods := data["pods"].([]string); len(pods) != 1 || pods[0] != "demo-0" {
		t.Fatalf("关联 Pod 缺失：%+v", data["pods"])
	}
	if nodes := data["nodes"].([]string); len(nodes) != 1 || nodes[0] != "node-a" {
		t.Fatalf("关联节点缺失：%+v", data["nodes"])
	}
	unmounted := byName["unmounted"]
	if unmounted["statsAvailable"] != false || unmounted["usedPct"] != nil || !strings.Contains(str(unmounted["reason"]), "未被任何 Pod 挂载") {
		t.Fatalf("未挂载 PVC 不应伪装为 0%%：%+v", unmounted)
	}
	if !strings.Contains(str(byName["pending"]["reason"]), "Pending") {
		t.Fatalf("Pending 原因缺失：%+v", byName["pending"])
	}
	if !strings.Contains(str(byName["legacy"]["reason"]), "Pending") || byName["legacy"]["storageClass"] != "legacy-sc" {
		t.Fatalf("API 中独立 PVC 未合并：%+v", byName["legacy"])
	}
	summary := res.(object)["summary"].(object)
	if summary["total"] != 4 || summary["withStats"] != 1 || summary["bound"] != 2 || summary["hasStats"] != true {
		t.Fatalf("PVC 汇总错误：%+v", summary)
	}
	if p := summary["usagePct"].(*float64); p == nil || math.Abs(*p-20) > 0.001 {
		t.Fatalf("PVC 汇总使用率错误：%+v", summary)
	}
}

func TestOvercommitFormulas(t *testing.T) {
	const GiB = 1073741824
	var combinedQuery string
	points := vmPoints(
		object{"metric": object{"panel": "alloc", "node": "n1", "resource": "cpu"}, "value": "10"},
		object{"metric": object{"panel": "alloc", "node": "n1", "resource": "memory"}, "value": fmt.Sprint(100 * GiB)},
		object{"metric": object{"panel": "capacity", "node": "n1", "resource": "cpu"}, "value": "12"},
		object{"metric": object{"panel": "capacity", "node": "n1", "resource": "memory"}, "value": fmt.Sprint(128 * GiB)},
		object{"metric": object{"panel": "podInfo", "namespace": "team", "pod": "web-1", "node": "n1"}, "value": "1"},
		object{"metric": object{"panel": "reqApp", "node": "n1", "namespace": "team", "pod": "web-1", "resource": "cpu"}, "value": "3"},
		object{"metric": object{"panel": "reqApp", "node": "n1", "namespace": "team", "pod": "web-1", "resource": "memory"}, "value": fmt.Sprint(20 * GiB)},
		object{"metric": object{"panel": "reqInit", "node": "n1", "namespace": "team", "pod": "web-1", "resource": "cpu"}, "value": "4"},
		object{"metric": object{"panel": "reqInit", "node": "n1", "namespace": "team", "pod": "web-1", "resource": "memory"}, "value": fmt.Sprint(8 * GiB)},
		object{"metric": object{"panel": "overheadCpu", "namespace": "team", "pod": "web-1"}, "value": "0.5"},
		object{"metric": object{"panel": "overheadMem", "namespace": "team", "pod": "web-1"}, "value": fmt.Sprint(1 * GiB)},
		object{"metric": object{"panel": "limApp", "node": "n1", "namespace": "team", "pod": "web-1", "resource": "cpu"}, "value": "6"},
		object{"metric": object{"panel": "limApp", "node": "n1", "namespace": "team", "pod": "web-1", "resource": "memory"}, "value": fmt.Sprint(40 * GiB)},
		object{"metric": object{"panel": "limInit", "node": "n1", "namespace": "team", "pod": "web-1", "resource": "cpu"}, "value": "2"},
		object{"metric": object{"panel": "usageCpu", "namespace": "team", "pod": "web-1"}, "value": "2"},
		object{"metric": object{"panel": "usageMem", "namespace": "team", "pod": "web-1"}, "value": fmt.Sprint(10 * GiB)},
		object{"metric": object{"panel": "podOwner", "namespace": "team", "pod": "web-1", "owner_kind": "ReplicaSet", "owner_name": "web-rs"}, "value": "1"},
		object{"metric": object{"panel": "rsOwner", "namespace": "team", "replicaset": "web-rs", "owner_kind": "Deployment", "owner_name": "web"}, "value": "1"},
		object{"metric": object{"panel": "nodeCpuPct", "node": "n1"}, "value": "25"},
		object{"metric": object{"panel": "nodeCores", "node": "n1"}, "value": "12"},
		object{"metric": object{"panel": "nodeMemPct", "node": "n1"}, "value": "50"},
		object{"metric": object{"panel": "nodeMemTotal", "node": "n1"}, "value": fmt.Sprint(128 * GiB)},
		object{"metric": object{"panel": "nodeMemAvail", "node": "n1"}, "value": fmt.Sprint(64 * GiB)},
		object{"metric": object{"panel": "quotaHard", "namespace": "team", "resource": "requests.cpu"}, "value": "8"},
		object{"metric": object{"panel": "quotaHard", "namespace": "team", "resource": "requests.memory"}, "value": fmt.Sprint(50 * GiB)},
		object{"metric": object{"panel": "quotaHard", "namespace": "team", "resource": "limits.cpu"}, "value": "12"},
		object{"metric": object{"panel": "quotaUsed", "namespace": "team", "resource": "requests.cpu"}, "value": "4.5"},
		object{"metric": object{"panel": "quotaUsed", "namespace": "team", "resource": "requests.memory"}, "value": fmt.Sprint(21 * GiB)},
		object{"metric": object{"panel": "quotaHard", "namespace": "quota-only", "resource": "requests.cpu"}, "value": "5"},
	)
	v, server := vmTestConn(t, func(q string) (int, string) {
		combinedQuery = q
		return 200, resultJSON(points)
	}, nil)
	defer server.Close()
	res, err := v.overcommitView(context.Background(), testVMProxy)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`kube_node_status_allocatable`, `phase=~"Running|Pending"`,
		`kube_pod_init_container_resource_requests`, `kube_pod_overhead_cpu_cores`,
		`kube_pod_init_container_resource_limits`, `kube_pod_owner`, `kube_replicaset_owner`,
		`kube_resourcequota`, `rate(container_cpu_usage_seconds_total`, `node_cpu_seconds_total`,
	} {
		if !strings.Contains(combinedQuery, want) {
			t.Fatalf("超分查询缺少 %s", want)
		}
	}
	oc := res.(object)
	cluster := oc["cluster"].(object)
	req := cluster["requests"].(object)
	lim := cluster["limits"].(object)
	act := cluster["actual"].(object)
	if math.Abs(req["cpu"].(float64)-4.5) > 1e-9 || math.Abs(lim["cpu"].(float64)-6) > 1e-9 {
		t.Fatalf("CPU requests/limits 计算错误（init 取最大 + overhead）：%+v %+v", req, lim)
	}
	if math.Abs(req["memory"].(float64)-(21*GiB)) > 1 || math.Abs(lim["memory"].(float64)-(40*GiB)) > 1 {
		t.Fatalf("内存 requests/limits 计算错误：%+v %+v", req, lim)
	}
	actCPU, actMem := act["cpu"].(*float64), act["memory"].(*float64)
	if actCPU == nil || actMem == nil || math.Abs(*actCPU-3) > 1e-9 || math.Abs(*actMem-(64*GiB)) > 1 {
		t.Fatalf("实际用量计算错误：%+v", act)
	}
	ratios := func(o object, key string) (float64, float64) {
		m := o[key].(object)
		return *m["cpu"].(*float64), *m["memory"].(*float64)
	}
	if rc, rm := ratios(cluster, "requestRatio"); math.Abs(rc-45) > 1e-6 || math.Abs(rm-21) > 1e-6 {
		t.Fatalf("Requests 占比应为 Requests/Allocatable：cpu=%v mem=%v", rc, rm)
	}
	if lc, lm := ratios(cluster, "limitRatio"); math.Abs(lc-60) > 1e-6 || math.Abs(lm-40) > 1e-6 {
		t.Fatalf("Limits 超分比错误：cpu=%v mem=%v", lc, lm)
	}
	if uc, um := ratios(cluster, "usageRatio"); math.Abs(uc-30) > 1e-6 || math.Abs(um-64) > 1e-6 {
		t.Fatalf("实际使用率错误：cpu=%v mem=%v", uc, um)
	}
	rem := cluster["remaining"].(object)
	if math.Abs(rem["cpu"].(float64)-5.5) > 1e-9 || math.Abs(rem["memory"].(float64)-(79*GiB)) > 1 {
		t.Fatalf("剩余可调度错误：%+v", rem)
	}
	nodes := oc["nodes"].([]object)
	if len(nodes) != 1 || nodes[0]["node"] != "n1" {
		t.Fatalf("节点行错误：%+v", nodes)
	}
	namespaces := oc["namespaces"].([]object)
	nsMap := map[string]object{}
	for _, row := range namespaces {
		nsMap[str(row["namespace"])] = row
	}
	team := nsMap["team"]
	if team == nil || team["denominator"] != "cluster-allocatable" || team["pods"] != 1 {
		t.Fatalf("命名空间行错误：%+v", namespaces)
	}
	if q := team["quota"].(object); q != nil {
		qrt := q["requests"].(object)
		qc := qrt["cpu"].(object)
		qHard, qUsed, qPct := qc["hard"].(*float64), qc["used"].(*float64), qc["usagePct"].(*float64)
		if qHard == nil || qUsed == nil || qPct == nil || *qHard != 8 || math.Abs(*qUsed-4.5) > 1e-9 || math.Abs(*qPct-56.25) > 1e-6 {
			t.Fatalf("ResourceQuota 计算错误：%+v", qc)
		}
	} else {
		t.Fatal("缺少 team ResourceQuota")
	}
	if nsMap["quota-only"] == nil || nsMap["quota-only"]["pods"] != 0 {
		t.Fatalf("仅配置 ResourceQuota 的命名空间应展示：%+v", namespaces)
	}
	wls := oc["workloads"].([]object)
	if len(wls) != 1 || wls[0]["kind"] != "Deployment" || wls[0]["name"] != "web" || math.Abs(wls[0]["requests"].(object)["cpu"].(float64)-4.5) > 1e-9 {
		t.Fatalf("工作负载归属映射错误：%+v", wls)
	}
	if notes := oc["notes"].([]string); len(notes) < 3 || !strings.Contains(strings.Join(notes, ""), "命名空间没有独立 Allocatable") {
		t.Fatalf("缺少口径说明：%+v", notes)
	}

	// 分母不可用（Allocatable 为 0）时比例必须为 nil，而不是 0 或 NaN/Inf
	if ratioPtr(5, 0, true, true) != nil || ratioPtr(5, 4, false, true) != nil || ratioPtr(5, 4, true, true) == nil {
		t.Fatal("ratioPtr 保护逻辑错误")
	}
}

func TestContainerExitAge(t *testing.T) {
	now := time.Now().Unix()
	v, server := vmTestConn(t, func(q string) (int, string) {
		points := []object{}
		for pod, ts := range map[string]int64{"recent": now - 300, "old": now - 86400, "unknown": 0} {
			points = append(points, object{"metric": object{"panel": "terminated", "pod": pod, "reason": "Error"}, "value": 1})
			if ts != 0 {
				points = append(points, object{"metric": object{"panel": "exitTime", "pod": pod}, "value": ts})
			}
		}
		return 200, resultJSON(vmPoints(points...))
	}, nil)
	defer server.Close()
	data, e := v.containersView(context.Background(), testVMProxy)
	if e != nil {
		t.Fatal(e)
	}
	bad := data.(object)["abnormal"].([]object)
	if len(bad) != 1 || bad[0]["pod"] != "recent" {
		t.Fatal(data)
	}
}

func TestContainerMetricsBeyondTop30(t *testing.T) {
	v, server := vmTestConn(t, func(q string) (int, string) {
		if strings.Contains(q, "topk(30") {
			t.Error("container metrics truncated")
		}
		var points []object
		for i := 1; i <= 64; i++ {
			for k, value := range map[string]int{"contMem": i, "contCPU": 65 - i} {
				points = append(points, object{"metric": object{"panel": k, "namespace": "app", "pod": fmt.Sprint(i), "container": "api"}, "value": value})
			}
		}
		return 200, resultJSON(vmPoints(points...))
	}, nil)
	defer server.Close()
	data, e := v.containersView(context.Background(), testVMProxy)
	if e != nil {
		t.Fatal(e)
	}
	rows := data.(object)["containers"].([]object)
	if len(rows) != 64 {
		t.Fatal(len(rows))
	}
	for _, r := range rows {
		if r["cpuMilli"].(float64)+r["memoryMiB"].(float64) != 65 {
			t.Fatal(r)
		}
	}
}

func TestNetworkRootAndPodTotals(t *testing.T) {
	v, server := vmTestConn(t, func(q string) (int, string) {
		if strings.Contains(q, "topk(") || !strings.Contains(q, `id="/"`) || !strings.Contains(q, "by(node,namespace,pod)") {
			t.Errorf("unexpected network query %s", q)
		}
		var points []object
		for _, dev := range []string{"eth0", "ens5"} {
			points = append(points, object{"metric": object{"panel": "netRx", "node": "a", "interface": dev}, "value": 100})
		}
		for i := 1; i <= 21; i++ {
			points = append(points, object{"metric": object{"panel": "podRx", "node": "a", "namespace": "demo", "pod": fmt.Sprint(i)}, "value": i})
		}
		points = append(points, object{"metric": object{"panel": "podTx", "node": "a", "namespace": "demo", "pod": "1"}, "value": 50})
		for _, panel := range []string{"networkMode", "podRx"} {
			points = append(points, object{"metric": object{"panel": panel, "node": "a", "namespace": "demo", "pod": "host", "host_network": "true"}, "value": 999})
		}
		return 200, resultJSON(vmPoints(points...))
	}, nil)
	defer server.Close()
	got, err := v.networkView(context.Background(), testVMProxy)
	if err != nil {
		t.Fatal(err)
	}
	node := got.(object)["nodes"].([]object)[0]
	pods := got.(object)["pods"].([]object)
	if node["rxBps"] != 200.0 || node["txBps"] != nil || node["podRxBps"] != 231.0 || node["podCount"] != 21 || len(pods) != 21 || pods[0]["totalBps"] != 51.0 || pods[1]["txBps"] != nil {
		t.Fatalf("unexpected totals %v %v", node, pods)
	}
}

func TestContainerBudget(t *testing.T) {
	v, server := vmTestConn(t, func(q string) (int, string) {
		var points []object
		for panel, value := range map[string]float64{"contCPU": 123, "requests": 0.25, "limits": 1, "qos": 1} {
			points = append(points, object{"metric": object{"panel": panel, "namespace": "demo", "pod": "api", "container": "main", "resource": "cpu", "qos_class": "Burstable"}, "value": value})
		}
		return 200, resultJSON(vmPoints(points...))
	}, nil)
	defer server.Close()
	data, err := v.containersView(context.Background(), testVMProxy)
	if err != nil {
		t.Fatal(err)
	}
	c := data.(object)["containers"].([]object)[0]
	if c["cpuRequest"] != 250.0 || c["cpuLimit"] != 1000.0 || c["qos"] != "Burstable" || c["memoryLimit"] != nil {
		t.Fatal(c)
	}
}

func TestWorkloadPodRollout(t *testing.T) {
	v, server := vmTestConn(t, func(q string) (int, string) {
		var points []object
		add := func(metric object, n float64) { points = append(points, object{"metric": metric, "value": n}) }
		if strings.Contains(q, "kube_deployment_spec_replicas") {
			add(object{"panel": "deployDesired", "namespace": "app", "deployment": "web"}, 2)
		} else {
			for _, pod := range []string{"old", "new", "done", "other"} {
				ns, phase := "app", "Running"
				if pod == "done" {
					phase = "Succeeded"
				}
				if pod == "other" {
					ns = "test"
				}
				add(object{"panel": "phase", "namespace": ns, "pod": pod, "phase": phase}, 1)
				add(object{"panel": "podOwner", "namespace": ns, "pod": pod, "owner_name": pod, "owner_kind": "ReplicaSet"}, 1)
				add(object{"panel": "rsOwner", "namespace": ns, "replicaset": pod, "owner_name": "web", "owner_kind": "Deployment"}, 1)
				for k, n := range map[string]float64{"cpu": 125, "cpuRequest": 250, "cpuLimit": 500, "memory": 128, "containers": 1, "cpuBound": 1} {
					if pod == "old" && k == "memory" {
						continue
					}
					add(object{"panel": k, "namespace": ns, "pod": pod}, n)
				}
			}
		}
		return 200, resultJSON(vmPoints(points...))
	}, nil)
	defer server.Close()
	result, err := v.workloadsView(context.Background(), testVMProxy)
	if err != nil {
		t.Fatal(err)
	}
	w := result.(object)["workloads"].([]object)[0]
	if len(w["pods"].([]object)) != 3 || w["activePods"] != 2.0 || w["cpu"] != 250.0 || w["cpuRequest"] != 500.0 || w["cpuLimit"] != 1000.0 || w["memorySamples"] != 1.0 {
		t.Fatalf("bad workload totals %v", w)
	}
}
