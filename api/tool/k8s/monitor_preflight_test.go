package k8s

import "testing"

func TestMonitorPreflight(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"labels":{"kubernetes.io/os":"linux"}}},{"metadata":{"labels":{"kubernetes.io/os":"windows"}}}]}`)
	for _, sc := range []string{`{}`, `{"allowVolumeExpansion":true}`} {
		report, err := monitorPreflight([]byte(sc), nodes, []string{"待创建 · Service/vmsingle", "保留 · Namespace/infra-ops-addons"})
		if err != nil || report["pods"] != 9 || report["ready"] != 1 || report["pending"] != 1 || report["expand"] != (sc != "{}") {
			t.Fatalf("report=%v err=%v", report, err)
		}
	}
	if _, err := monitorPreflight([]byte("{}"), []byte(`{"items":[]}`), nil); err == nil {
		t.Fatal("missing Linux nodes must block installation")
	}
}

func TestMonitorPressureReport(t *testing.T) {
	nodes := []byte(`{"items":[
		{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"spec":{},"status":{"conditions":[{"type":"Ready","status":"True"}],"allocatable":{"cpu":"4","memory":"8Gi"}}},
		{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"spec":{},"status":{"conditions":[{"type":"Ready","status":"True"}],"allocatable":{"cpu":"4","memory":"8Gi"}}},
		{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"spec":{"unschedulable":true},"status":{"conditions":[{"type":"Ready","status":"True"}],"allocatable":{"cpu":"16","memory":"64Gi"}}}
	]}`)
	pods := []byte(`{"items":[
		{"status":{"phase":"Running"},"spec":{"containers":[{"resources":{"requests":{"cpu":"500m","memory":"512Mi"},"limits":{"cpu":"1","memory":"1Gi"}}}],"initContainers":[{"resources":{"requests":{"cpu":"1","memory":"1Gi"},"limits":{"cpu":"1500m","memory":"2Gi"}}}]}},
		{"status":{"phase":"Pending"},"spec":{"containers":[{"resources":{"requests":{"cpu":"2","memory":"2Gi"},"limits":{"cpu":"2","memory":"4Gi"}}}]}},
		{"status":{"phase":"Succeeded"},"spec":{"containers":[{"resources":{"requests":{"cpu":"8","memory":"32Gi"}}}]}}
	]}`)
	report := monitorPressureReport(nodes, pods, "", 9)
	if report["available"] != true || report["status"] != "ok" || report["nodes"] != 2 {
		t.Fatalf("report=%v", report)
	}
	cpu := obj(report["cpu"])
	mem := obj(report["memory"])
	projected := obj(report["projected"])
	if cpu["allocatableMilli"] != 8000.0 || cpu["requestMilli"] != 3000.0 || cpu["limitMilli"] != 3500.0 || cpu["requestPct"] != 37.5 {
		t.Fatalf("cpu=%v", cpu)
	}
	if mem["allocatableBytes"] != 16.0*1024*1024*1024 || mem["requestBytes"] != 3.0*1024*1024*1024 || mem["requestPct"] != 18.8 {
		t.Fatalf("mem=%v", mem)
	}
	if obj(report["suite"])["cpuMilli"] != 450.0 || projected["cpuRequestPct"] != 43.1 || projected["memoryRequestPct"] != 22.3 {
		t.Fatalf("suite=%v projected=%v", report["suite"], projected)
	}
	degraded := monitorPressureReport(nodes, nil, "forbidden", 9)
	if degraded["available"] != false || degraded["status"] != "unknown" || len(obj(degraded["cpu"])) == 0 {
		t.Fatalf("degraded=%v", degraded)
	}
	if len(degraded["warnings"].([]string)) == 0 {
		t.Fatal("expected degradation warning")
	}
}
