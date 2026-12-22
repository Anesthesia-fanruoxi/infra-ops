package k8s

import (
	"context"
	"errors"
	"fmt"
	"sort"
)

type overcommitPod struct {
	ns, name, node, ownerKind, ownerName string
	reqCPU, reqMem, limCPU, limMem       float64
	hasReqCPU, hasReqMem                 bool
	hasLimCPU, hasLimMem                 bool
	useCPU, useMem                       float64
	hasUseCPU, hasUseMem                 bool
}

func addToMap(m map[string]map[string]float64, node, res string, value float64) {
	if m[node] == nil {
		m[node] = map[string]float64{}
	}
	m[node][res] += value
}

func (v connection) overcommitView(ctx context.Context, proxy string) (any, error) {
	base := `job="node-exporter"`
	exprs := []namedExpr{
		panelExpr("alloc", `max by(node,resource)(kube_node_status_allocatable{resource=~"cpu|memory"})`),
		panelExpr("capacity", `max by(node,resource)(kube_node_status_capacity{resource=~"cpu|memory"})`),
		panelExpr("reqApp", `sum by(node,namespace,pod,resource)(kube_pod_container_resource_requests{node!="",resource=~"cpu|memory"} and on(namespace,pod) (kube_pod_status_phase{phase=~"Running|Pending"} == 1))`),
		panelExpr("reqInit", `max by(node,namespace,pod,resource)(kube_pod_init_container_resource_requests{node!="",resource=~"cpu|memory"} and on(namespace,pod) (kube_pod_status_phase{phase=~"Running|Pending"} == 1))`),
		panelExpr("limApp", `sum by(node,namespace,pod,resource)(kube_pod_container_resource_limits{node!="",resource=~"cpu|memory"} and on(namespace,pod) (kube_pod_status_phase{phase=~"Running|Pending"} == 1))`),
		panelExpr("limInit", `max by(node,namespace,pod,resource)(kube_pod_init_container_resource_limits{node!="",resource=~"cpu|memory"} and on(namespace,pod) (kube_pod_status_phase{phase=~"Running|Pending"} == 1))`),
		panelExpr("overheadCpu", `max by(namespace,pod)(kube_pod_overhead_cpu_cores)`),
		panelExpr("overheadMem", `max by(namespace,pod)(kube_pod_overhead_memory_bytes)`),
		panelExpr("podInfo", `max by(namespace,pod,node)(kube_pod_info{node!=""})`),
		panelExpr("podOwner", `max by(namespace,pod,owner_kind,owner_name)(kube_pod_owner{owner_is_controller="true"})`),
		panelExpr("rsOwner", `max by(namespace,replicaset,owner_kind,owner_name)(kube_replicaset_owner)`),
		panelExpr("usageCpu", `sum by(namespace,pod)(rate(container_cpu_usage_seconds_total{job="cadvisor",pod!="",container!="",container!="POD"}[2m]))`),
		panelExpr("usageMem", `sum by(namespace,pod)(container_memory_working_set_bytes{job="cadvisor",pod!="",container!="",container!="POD"})`),
		panelExpr("nodeCpuPct", `100*(1-avg by(node)(rate(node_cpu_seconds_total{`+base+`,mode="idle"}[2m])))`),
		panelExpr("nodeMemPct", `100*(1-max by(node)(node_memory_MemAvailable_bytes{`+base+`})/max by(node)(node_memory_MemTotal_bytes{`+base+`}))`),
		panelExpr("nodeMemTotal", `max by(node)(node_memory_MemTotal_bytes{`+base+`})`),
		panelExpr("nodeMemAvail", `max by(node)(node_memory_MemAvailable_bytes{`+base+`})`),
		panelExpr("nodeCores", `count by(node)(node_cpu_seconds_total{`+base+`,mode="idle"})`),
		panelExpr("quotaHard", `max by(namespace,resource)(kube_resourcequota{type="hard",resource=~"requests.cpu|requests.memory|limits.cpu|limits.memory"})`),
		panelExpr("quotaUsed", `max by(namespace,resource)(kube_resourcequota{type="used",resource=~"requests.cpu|requests.memory|limits.cpu|limits.memory"})`),
	}
	panels, warnings := v.runPanels(ctx, proxy, exprs)
	nodeAlloc := map[string]map[string]float64{}
	nodeCap := map[string]map[string]float64{}
	for _, p := range panels["alloc"] {
		addToMap(nodeAlloc, p.Metric["node"], p.Metric["resource"], p.Value)
	}
	for _, p := range panels["capacity"] {
		addToMap(nodeCap, p.Metric["node"], p.Metric["resource"], p.Value)
	}
	pods := map[string]*overcommitPod{}
	ensurePod := func(ns, name string) *overcommitPod {
		key := ns + "/" + name
		if p, ok := pods[key]; ok {
			return p
		}
		p := &overcommitPod{ns: ns, name: name}
		pods[key] = p
		return p
	}
	podNode := map[string]string{}
	for _, p := range panels["podInfo"] {
		key := p.Metric["namespace"] + "/" + p.Metric["pod"]
		if p.Metric["node"] != "" {
			podNode[key] = p.Metric["node"]
		}
	}
	appReq := map[string]map[string]float64{}
	initReq := map[string]map[string]float64{}
	appLim := map[string]map[string]float64{}
	initLim := map[string]map[string]float64{}
	for _, pair := range []struct {
		key  string
		dest map[string]map[string]float64
	}{
		{"reqApp", appReq}, {"reqInit", initReq}, {"limApp", appLim}, {"limInit", initLim},
	} {
		for _, p := range panels[pair.key] {
			ns, pod := p.Metric["namespace"], p.Metric["pod"]
			if ns == "" || pod == "" {
				continue
			}
			key := ns + "/" + pod
			item := ensurePod(ns, pod)
			if item.node == "" && p.Metric["node"] != "" {
				item.node = p.Metric["node"]
			}
			if pair.dest[key] == nil {
				pair.dest[key] = map[string]float64{}
			}
			pair.dest[key][p.Metric["resource"]] += p.Value
		}
	}
	overheadCPU := map[string]float64{}
	overheadMem := map[string]float64{}
	for _, p := range panels["overheadCpu"] {
		key := p.Metric["namespace"] + "/" + p.Metric["pod"]
		ensurePod(p.Metric["namespace"], p.Metric["pod"]).hasReqCPU = true
		overheadCPU[key] = p.Value
	}
	for _, p := range panels["overheadMem"] {
		key := p.Metric["namespace"] + "/" + p.Metric["pod"]
		ensurePod(p.Metric["namespace"], p.Metric["pod"]).hasReqMem = true
		overheadMem[key] = p.Value
	}
	for _, p := range panels["usageCpu"] {
		item := ensurePod(p.Metric["namespace"], p.Metric["pod"])
		item.useCPU = p.Value
		item.hasUseCPU = true
	}
	for _, p := range panels["usageMem"] {
		item := ensurePod(p.Metric["namespace"], p.Metric["pod"])
		item.useMem = p.Value
		item.hasUseMem = true
	}
	for key, item := range pods {
		if node := podNode[key]; node != "" {
			item.node = node
		}
		appCpu, appCpuOK := appReq[key]["cpu"]
		if appCpuOK || initReq[key]["cpu"] != 0 || overheadCPU[key] != 0 {
			item.hasReqCPU = true
			item.reqCPU = maxFloat(appCpu, initReq[key]["cpu"]) + overheadCPU[key]
		}
		appMem, appMemOK := appReq[key]["memory"]
		if appMemOK || initReq[key]["memory"] != 0 || overheadMem[key] != 0 {
			item.hasReqMem = true
			item.reqMem = maxFloat(appMem, initReq[key]["memory"]) + overheadMem[key]
		}
		limCpu, limCpuOK := appLim[key]["cpu"]
		if limCpuOK || initLim[key]["cpu"] != 0 {
			item.hasLimCPU = true
			item.limCPU = maxFloat(limCpu, initLim[key]["cpu"])
		}
		limMem, limMemOK := appLim[key]["memory"]
		if limMemOK || initLim[key]["memory"] != 0 {
			item.hasLimMem = true
			item.limMem = maxFloat(limMem, initLim[key]["memory"])
		}
	}
	// 控制器归属，ReplicaSet 映射到 Deployment
	rsOwner := map[string][2]string{}
	for _, p := range panels["rsOwner"] {
		if p.Metric["owner_kind"] != "" && p.Metric["owner_name"] != "" {
			rsOwner[p.Metric["namespace"]+"/"+p.Metric["replicaset"]] = [2]string{p.Metric["owner_kind"], p.Metric["owner_name"]}
		}
	}
	for _, p := range panels["podOwner"] {
		item := ensurePod(p.Metric["namespace"], p.Metric["pod"])
		kind, name := p.Metric["owner_kind"], p.Metric["owner_name"]
		if kind == "ReplicaSet" {
			if owner, ok := rsOwner[p.Metric["namespace"]+"/"+name]; ok {
				kind, name = owner[0], owner[1]
			}
		}
		item.ownerKind, item.ownerName = kind, name
	}
	nodePctCPU := map[string]float64{}
	nodeMemTotal := map[string]float64{}
	nodeMemAvail := map[string]float64{}
	nodeCores := map[string]float64{}
	for _, p := range panels["nodeCpuPct"] {
		nodePctCPU[p.Metric["node"]] = p.Value
	}
	for _, p := range panels["nodeMemTotal"] {
		nodeMemTotal[p.Metric["node"]] = p.Value
	}
	for _, p := range panels["nodeMemAvail"] {
		nodeMemAvail[p.Metric["node"]] = p.Value
	}
	for _, p := range panels["nodeCores"] {
		nodeCores[p.Metric["node"]] = p.Value
	}
	nodeReq := map[string]map[string]float64{}
	nodeLim := map[string]map[string]float64{}
	nsReq := map[string]map[string]float64{}
	nsLim := map[string]map[string]float64{}
	nsCount := map[string]int{}
	nsUseCPU := map[string]float64{}
	nsUseMem := map[string]float64{}
	nsHasUseCPU := map[string]bool{}
	nsHasUseMem := map[string]bool{}
	wlReq := map[string]map[string]float64{}
	wlLim := map[string]map[string]float64{}
	wlUseCPU := map[string]float64{}
	wlUseMem := map[string]float64{}
	wlHasUseCPU := map[string]bool{}
	wlHasUseMem := map[string]bool{}
	wlCount := map[string]int{}
	wlMeta := map[string][3]string{}
	podCount := 0
	for _, pod := range pods {
		podCount++
		nsCount[pod.ns]++
		if nsReq[pod.ns] == nil {
			nsReq[pod.ns] = map[string]float64{}
		}
		if nsLim[pod.ns] == nil {
			nsLim[pod.ns] = map[string]float64{}
		}
		if pod.hasReqCPU {
			nsReq[pod.ns]["cpu"] += pod.reqCPU
		}
		if pod.hasReqMem {
			nsReq[pod.ns]["memory"] += pod.reqMem
		}
		if pod.hasLimCPU {
			nsLim[pod.ns]["cpu"] += pod.limCPU
		}
		if pod.hasLimMem {
			nsLim[pod.ns]["memory"] += pod.limMem
		}
		if pod.hasUseCPU {
			nsUseCPU[pod.ns] += pod.useCPU
			nsHasUseCPU[pod.ns] = true
		}
		if pod.hasUseMem {
			nsUseMem[pod.ns] += pod.useMem
			nsHasUseMem[pod.ns] = true
		}
		if pod.node != "" {
			if nodeReq[pod.node] == nil {
				nodeReq[pod.node] = map[string]float64{}
			}
			if nodeLim[pod.node] == nil {
				nodeLim[pod.node] = map[string]float64{}
			}
			if pod.hasReqCPU {
				nodeReq[pod.node]["cpu"] += pod.reqCPU
			}
			if pod.hasReqMem {
				nodeReq[pod.node]["memory"] += pod.reqMem
			}
			if pod.hasLimCPU {
				nodeLim[pod.node]["cpu"] += pod.limCPU
			}
			if pod.hasLimMem {
				nodeLim[pod.node]["memory"] += pod.limMem
			}
		}
		kind, name := pod.ownerKind, pod.ownerName
		if kind == "" || name == "" {
			kind, name = "Pod", pod.name
		}
		wkey := pod.ns + "/" + kind + "/" + name
		wlMeta[wkey] = [3]string{pod.ns, kind, name}
		wlCount[wkey]++
		if wlReq[wkey] == nil {
			wlReq[wkey] = map[string]float64{}
		}
		if wlLim[wkey] == nil {
			wlLim[wkey] = map[string]float64{}
		}
		if pod.hasReqCPU {
			wlReq[wkey]["cpu"] += pod.reqCPU
		}
		if pod.hasReqMem {
			wlReq[wkey]["memory"] += pod.reqMem
		}
		if pod.hasLimCPU {
			wlLim[wkey]["cpu"] += pod.limCPU
		}
		if pod.hasLimMem {
			wlLim[wkey]["memory"] += pod.limMem
		}
		if pod.hasUseCPU {
			wlUseCPU[wkey] += pod.useCPU
			wlHasUseCPU[wkey] = true
		}
		if pod.hasUseMem {
			wlUseMem[wkey] += pod.useMem
			wlHasUseMem[wkey] = true
		}
	}
	nodeNames := map[string]bool{}
	for name := range nodeAlloc {
		nodeNames[name] = true
	}
	for name := range nodeReq {
		nodeNames[name] = true
	}
	nodeRows := make([]object, 0, len(nodeNames))
	var totalCapCPU, totalCapMem, totalAllocCPU, totalAllocMem, totalReqCPU, totalReqMem, totalLimCPU, totalLimMem float64
	var actualCPU, actualMem float64
	actualCPUKnown, actualMemKnown := false, false
	for name := range nodeNames {
		allocCPU, allocMem := nodeAlloc[name]["cpu"], nodeAlloc[name]["memory"]
		capCPU, capMem := nodeCap[name]["cpu"], nodeCap[name]["memory"]
		reqCPU, reqMem := nodeReq[name]["cpu"], nodeReq[name]["memory"]
		limCPU, limMem := nodeLim[name]["cpu"], nodeLim[name]["memory"]
		totalCapCPU += capCPU
		totalCapMem += capMem
		totalAllocCPU += allocCPU
		totalAllocMem += allocMem
		totalReqCPU += reqCPU
		totalReqMem += reqMem
		totalLimCPU += limCPU
		totalLimMem += limMem
		row := object{
			"node":         name,
			"capacity":     object{"cpu": capCPU, "memory": capMem},
			"allocatable":  object{"cpu": allocCPU, "memory": allocMem},
			"requests":     object{"cpu": reqCPU, "memory": reqMem},
			"limits":       object{"cpu": limCPU, "memory": limMem},
			"requestRatio": object{"cpu": ratioPtr(reqCPU, allocCPU, true, allocCPU > 0), "memory": ratioPtr(reqMem, allocMem, true, allocMem > 0)},
			"limitRatio":   object{"cpu": ratioPtr(limCPU, allocCPU, true, allocCPU > 0), "memory": ratioPtr(limMem, allocMem, true, allocMem > 0)},
			"remaining":    object{"cpu": allocCPU - reqCPU, "memory": allocMem - reqMem},
		}
		var nodeActualCPU, nodeActualMem float64
		nodeHasCPU, nodeHasMem := false, false
		if pct, ok := nodePctCPU[name]; ok {
			cores := nodeCores[name]
			if cores == 0 {
				cores = allocCPU
			}
			if cores > 0 {
				nodeActualCPU = pct / 100 * cores
				nodeHasCPU = true
				actualCPU += nodeActualCPU
				actualCPUKnown = true
			}
		}
		if total, ok := nodeMemTotal[name]; ok {
			if avail, ok2 := nodeMemAvail[name]; ok2 {
				nodeActualMem = total - avail
				nodeHasMem = true
				actualMem += nodeActualMem
				actualMemKnown = true
			}
		}
		row["actual"] = object{
			"cpu":    nullableFloat(nodeActualCPU, nodeHasCPU),
			"memory": nullableFloat(nodeActualMem, nodeHasMem),
		}
		row["usageRatio"] = object{
			"cpu":    ratioPtr(nodeActualCPU, allocCPU, nodeHasCPU, allocCPU > 0),
			"memory": ratioPtr(nodeActualMem, allocMem, nodeHasMem, allocMem > 0),
		}
		nodeRows = append(nodeRows, row)
	}
	sort.Slice(nodeRows, func(i, j int) bool { return fmt.Sprint(nodeRows[i]["node"]) < fmt.Sprint(nodeRows[j]["node"]) })

	cluster := object{
		"capacity":    object{"cpu": totalCapCPU, "memory": totalCapMem},
		"allocatable": object{"cpu": totalAllocCPU, "memory": totalAllocMem},
		"requests":    object{"cpu": totalReqCPU, "memory": totalReqMem},
		"limits":      object{"cpu": totalLimCPU, "memory": totalLimMem},
		"actual": object{
			"cpu":    nullableFloat(actualCPU, actualCPUKnown),
			"memory": nullableFloat(actualMem, actualMemKnown),
		},
		"requestRatio": object{
			"cpu":    ratioPtr(totalReqCPU, totalAllocCPU, true, totalAllocCPU > 0),
			"memory": ratioPtr(totalReqMem, totalAllocMem, true, totalAllocMem > 0),
		},
		"limitRatio": object{
			"cpu":    ratioPtr(totalLimCPU, totalAllocCPU, true, totalAllocCPU > 0),
			"memory": ratioPtr(totalLimMem, totalAllocMem, true, totalAllocMem > 0),
		},
		"usageRatio": object{
			"cpu":    ratioPtr(actualCPU, totalAllocCPU, actualCPUKnown, totalAllocCPU > 0),
			"memory": ratioPtr(actualMem, totalAllocMem, actualMemKnown, totalAllocMem > 0),
		},
		"remaining": object{"cpu": totalAllocCPU - totalReqCPU, "memory": totalAllocMem - totalReqMem},
		"podCount":  podCount,
		"nodes":     len(nodeRows),
	}
	type quotaCell struct {
		Hard, Used       float64
		HasHard, HasUsed bool
	}
	quota := map[string]map[string]*quotaCell{}
	quotaCellFor := func(ns, res string) *quotaCell {
		if quota[ns] == nil {
			quota[ns] = map[string]*quotaCell{}
		}
		if quota[ns][res] == nil {
			quota[ns][res] = &quotaCell{}
		}
		return quota[ns][res]
	}
	for _, p := range panels["quotaHard"] {
		cell := quotaCellFor(p.Metric["namespace"], p.Metric["resource"])
		cell.Hard, cell.HasHard = p.Value, true
	}
	for _, p := range panels["quotaUsed"] {
		cell := quotaCellFor(p.Metric["namespace"], p.Metric["resource"])
		cell.Used, cell.HasUsed = p.Value, true
	}
	nsSet := map[string]bool{}
	for ns := range nsReq {
		nsSet[ns] = true
	}
	for ns := range quota {
		nsSet[ns] = true
	}
	nsRows := make([]object, 0, len(nsSet))
	for ns := range nsSet {
		reqCPU, reqMem := nsReq[ns]["cpu"], nsReq[ns]["memory"]
		limCPU, limMem := nsLim[ns]["cpu"], nsLim[ns]["memory"]
		row := object{
			"namespace": ns, "pods": nsCount[ns],
			"denominator": "cluster-allocatable",
			"requests":    object{"cpu": reqCPU, "memory": reqMem},
			"limits":      object{"cpu": limCPU, "memory": limMem},
			"actual": object{
				"cpu":    nullableFloat(nsUseCPU[ns], nsHasUseCPU[ns]),
				"memory": nullableFloat(nsUseMem[ns], nsHasUseMem[ns]),
			},
			"requestRatio": object{
				"cpu":    ratioPtr(reqCPU, totalAllocCPU, nsCount[ns] > 0 || reqCPU > 0, totalAllocCPU > 0),
				"memory": ratioPtr(reqMem, totalAllocMem, nsCount[ns] > 0 || reqMem > 0, totalAllocMem > 0),
			},
			"limitRatio": object{
				"cpu":    ratioPtr(limCPU, totalAllocCPU, limCPU > 0, totalAllocCPU > 0),
				"memory": ratioPtr(limMem, totalAllocMem, limMem > 0, totalAllocMem > 0),
			},
			"usageRatio": object{
				"cpu":    ratioPtr(nsUseCPU[ns], totalAllocCPU, nsHasUseCPU[ns], totalAllocCPU > 0),
				"memory": ratioPtr(nsUseMem[ns], totalAllocMem, nsHasUseMem[ns], totalAllocMem > 0),
			},
		}
		if q := quota[ns]; q != nil {
			buildQuota := func(cpuHard, cpuUsed, memHard, memUsed float64, hasCPUHard, hasCPUUsed, hasMemHard, hasMemUsed bool) object {
				return object{
					"cpu":    object{"hard": nullableFloat(cpuHard, hasCPUHard), "used": nullableFloat(cpuUsed, hasCPUUsed), "usagePct": ratioPtr(cpuUsed, cpuHard, hasCPUUsed, hasCPUHard && cpuHard > 0)},
					"memory": object{"hard": nullableFloat(memHard, hasMemHard), "used": nullableFloat(memUsed, hasMemUsed), "usagePct": ratioPtr(memUsed, memHard, hasMemUsed, hasMemHard && memHard > 0)},
				}
			}
			rc, rm := q["requests.cpu"], q["requests.memory"]
			lc, lm := q["limits.cpu"], q["limits.memory"]
			if rc == nil {
				rc = &quotaCell{}
			}
			if rm == nil {
				rm = &quotaCell{}
			}
			if lc == nil {
				lc = &quotaCell{}
			}
			if lm == nil {
				lm = &quotaCell{}
			}
			row["quota"] = object{
				"requests": buildQuota(rc.Hard, rc.Used, rm.Hard, rm.Used, rc.HasHard, rc.HasUsed, rm.HasHard, rm.HasUsed),
				"limits":   buildQuota(lc.Hard, lc.Used, lm.Hard, lm.Used, lc.HasHard, lc.HasUsed, lm.HasHard, lm.HasUsed),
			}
		}
		nsRows = append(nsRows, row)
	}
	sort.Slice(nsRows, func(i, j int) bool {
		return ptrValue(obj(nsRows[i]["limitRatio"])["memory"]) > ptrValue(obj(nsRows[j]["limitRatio"])["memory"])
	})
	wlRows := make([]object, 0, len(wlMeta))
	for key, meta := range wlMeta {
		reqCPU, reqMem := wlReq[key]["cpu"], wlReq[key]["memory"]
		limCPU, limMem := wlLim[key]["cpu"], wlLim[key]["memory"]
		wlRows = append(wlRows, object{
			"namespace": meta[0], "kind": meta[1], "name": meta[2], "pods": wlCount[key],
			"denominator": "cluster-allocatable",
			"requests":    object{"cpu": reqCPU, "memory": reqMem},
			"limits":      object{"cpu": limCPU, "memory": limMem},
			"actual": object{
				"cpu":    nullableFloat(wlUseCPU[key], wlHasUseCPU[key]),
				"memory": nullableFloat(wlUseMem[key], wlHasUseMem[key]),
			},
			"requestRatio": object{
				"cpu":    ratioPtr(reqCPU, totalAllocCPU, wlCount[key] > 0, totalAllocCPU > 0),
				"memory": ratioPtr(reqMem, totalAllocMem, wlCount[key] > 0, totalAllocMem > 0),
			},
			"limitRatio": object{
				"cpu":    ratioPtr(limCPU, totalAllocCPU, limCPU > 0, totalAllocCPU > 0),
				"memory": ratioPtr(limMem, totalAllocMem, limMem > 0, totalAllocMem > 0),
			},
			"usageRatio": object{
				"cpu":    ratioPtr(wlUseCPU[key], totalAllocCPU, wlHasUseCPU[key], totalAllocCPU > 0),
				"memory": ratioPtr(wlUseMem[key], totalAllocMem, wlHasUseMem[key], totalAllocMem > 0),
			},
		})
	}
	maxRatio := func(row object) float64 {
		score := 0.0
		for _, key := range []string{"limitRatio", "requestRatio"} {
			part := obj(row[key])
			for _, res := range []string{"cpu", "memory"} {
				if p, ok := part[res].(*float64); ok && p != nil && *p > score {
					score = *p
				}
			}
		}
		return score
	}
	sort.Slice(wlRows, func(i, j int) bool {
		si, sj := maxRatio(wlRows[i]), maxRatio(wlRows[j])
		if si != sj {
			return si > sj
		}
		return fmt.Sprint(wlRows[i]["namespace"], wlRows[i]["kind"], wlRows[i]["name"]) < fmt.Sprint(wlRows[j]["namespace"], wlRows[j]["kind"], wlRows[j]["name"])
	})
	if len(wlRows) > 60 {
		wlRows = wlRows[:60]
	}
	notes := []string{
		"命名空间没有独立 Allocatable，命名空间与工作负载的占比统一以集群 Allocatable 为分母；ResourceQuota 单独展示。",
		"已完成（Succeeded/Failed）的 Pod 不计入 Requests/Limits；有效值按 max(应用容器合计, 初始化容器最大值) + Pod Overhead 计算；未设置 Limits 的容器不计入 Limits 合计。",
		"资源超分表示调度声明超过可分配量，不等同于实际资源不足；实际使用率请结合 Actual Usage 判断。",
	}
	return object{
		"cluster": cluster, "nodes": nodeRows, "namespaces": nsRows, "workloads": wlRows,
		"notes": notes, "warnings": warnings,
	}, nil
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// ---------- 趋势 ----------

type rangeDef struct {
	key   string
	query string
}

func (v connection) trendsView(ctx context.Context, proxy string, start, end, step int64) (any, error) {
	base := `job="node-exporter"`
	defs := []rangeDef{
		{"cpu", `100*(1-avg(rate(node_cpu_seconds_total{` + base + `,mode="idle"}[2m])))`},
		{"memory", `100*(1-sum(node_memory_MemAvailable_bytes{` + base + `})/sum(node_memory_MemTotal_bytes{` + base + `}))`},
		{"disk", `100*(1-sum(node_filesystem_avail_bytes{` + base + `,` + rootFS + `})/sum(node_filesystem_size_bytes{` + base + `,` + rootFS + `}))`},
		{"rx", `sum(rate(container_network_receive_bytes_total{` + rootNet + `,` + netFilter + `}[2m]))`},
		{"tx", `sum(rate(container_network_transmit_bytes_total{` + rootNet + `,` + netFilter + `}[2m]))`},
		{"pods", `sum by(phase)(kube_pod_status_phase)`},
		{"restarts", `sum(increase(kube_pod_container_status_restarts_total[1h]))`},
	}
	return v.runRangeSet(ctx, proxy, defs, start, end, step), nil
}

func (v connection) runRangeSet(ctx context.Context, proxy string, defs []rangeDef, start, end, step int64) object {
	type result struct {
		key    string
		series []vmRangeSeries
		err    error
	}
	ch := make(chan result, len(defs))
	sem := make(chan struct{}, 4)
	for _, def := range defs {
		def := def
		go func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			series, err := v.vmRange(ctx, proxy, def.query, start, end, step)
			ch <- result{key: def.key, series: series, err: err}
		}()
	}
	seriesMap := map[string][]vmRangeSeries{}
	for _, def := range defs {
		seriesMap[def.key] = []vmRangeSeries{}
	}
	warnings := []string{}
	for range defs {
		res := <-ch
		if res.err != nil {
			warnings = append(warnings, res.key+" 时序查询失败："+res.err.Error())
			continue
		}
		seriesMap[res.key] = res.series
	}
	return object{
		"start": start, "end": end, "step": step, "series": seriesMap, "warnings": warnings,
	}
}

func (v connection) trends(ctx context.Context, proxy string, start, end, step int64, minutes int64) (any, error) {
	out, err := v.trendsView(ctx, proxy, start, end, step)
	if err != nil {
		return nil, err
	}
	objOut := obj(out)
	objOut["minutes"] = minutes
	return objOut, nil
}

// ---------- 资源历史曲线 ----------

func (v connection) seriesView(ctx context.Context, proxy, view string, q map[string]string, start, end, step int64) (any, error) {
	base := `job="node-exporter"`
	var defs []rangeDef
	switch view {
	case "namespace":
		ns := q["namespace"]
		if !valid.MatchString(ns) || len(ns) > 63 {
			return nil, errors.New("请选择有效的命名空间")
		}
		selector := fmt.Sprintf(`job="cadvisor",namespace=%q,pod!="",container!="",container!="POD"`, ns)
		defs = []rangeDef{
			{"rx", fmt.Sprintf(`sum(rate(container_network_receive_bytes_total{job="cadvisor",namespace=%q,pod!="",interface!="lo"}[2m]))`, ns)},
			{"tx", fmt.Sprintf(`sum(rate(container_network_transmit_bytes_total{job="cadvisor",namespace=%q,pod!="",interface!="lo"}[2m]))`, ns)},
			{"cpu", fmt.Sprintf(`sum(rate(container_cpu_usage_seconds_total{%s}[2m]))*1000`, selector)},
			{"memory", fmt.Sprintf(`sum(container_memory_working_set_bytes{%s})/1048576`, selector)},
		}
	case "node":
		node := q["node"]
		if node == "" || !valid.MatchString(node) {
			return nil, errors.New("请选择有效的节点")
		}
		defs = []rangeDef{
			{"cpu", fmt.Sprintf(`100*(1-avg(rate(node_cpu_seconds_total{%s,node=%q,mode="idle"}[2m])))`, base, node)},
			{"memory", fmt.Sprintf(`100*(1-max(node_memory_MemAvailable_bytes{%s,node=%q})/max(node_memory_MemTotal_bytes{%s,node=%q}))`, base, node, base, node)},
			{"disk", fmt.Sprintf(`100*(1-max(node_filesystem_avail_bytes{%s,node=%q,mountpoint="/",%s})/max(node_filesystem_size_bytes{%s,node=%q,mountpoint="/",%s}))`, base, node, rootFS, base, node, rootFS)},
			{"rx", fmt.Sprintf(`sum(rate(container_network_receive_bytes_total{%s,node=%q,%s}[2m]))`, rootNet, node, netFilter)},
			{"tx", fmt.Sprintf(`sum(rate(container_network_transmit_bytes_total{%s,node=%q,%s}[2m]))`, rootNet, node, netFilter)},
			{"load1", fmt.Sprintf(`max(node_load1{%s,node=%q})`, base, node)},
			{"diskRead", fmt.Sprintf(`sum(rate(node_disk_read_bytes_total{%s,node=%q,%s}[2m]))`, base, node, diskFilter)},
			{"diskWrite", fmt.Sprintf(`sum(rate(node_disk_written_bytes_total{%s,node=%q,%s}[2m]))`, base, node, diskFilter)},
		}
	case "pvc":
		ns, pvc := q["namespace"], q["persistentvolumeclaim"]
		if ns == "" || pvc == "" || !valid.MatchString(ns) || !valid.MatchString(pvc) {
			return nil, errors.New("请选择有效的 PVC")
		}
		sel := fmt.Sprintf(`namespace=%q,persistentvolumeclaim=%q`, ns, pvc)
		defs = []rangeDef{
			{"usage", fmt.Sprintf(`100*max(kubelet_volume_stats_used_bytes{%s})/max(kubelet_volume_stats_capacity_bytes{%s})`, sel, sel)},
			{"used", fmt.Sprintf(`max(kubelet_volume_stats_used_bytes{%s})/1048576`, sel)},
			{"capacity", fmt.Sprintf(`max(kubelet_volume_stats_capacity_bytes{%s})/1048576`, sel)},
			{"inode", fmt.Sprintf(`100*max(kubelet_volume_stats_inodes_used{%s})/max(kubelet_volume_stats_inodes{%s})`, sel, sel)},
		}
	case "pod":
		ns, pod := q["namespace"], q["pod"]
		if ns == "" || pod == "" || !valid.MatchString(ns) || !valid.MatchString(pod) {
			return nil, errors.New("请选择有效的 Pod")
		}
		sel := fmt.Sprintf(`namespace=%q,pod=%q,container!="",container!="POD"`, ns, pod)
		defs = []rangeDef{
			{"cpu", `rate(container_cpu_usage_seconds_total{job="cadvisor",` + sel + `}[2m])*1000`},
			{"memory", `container_memory_working_set_bytes{job="cadvisor",` + sel + `}/1048576`},
			{"restarts", `kube_pod_container_status_restarts_total{` + fmt.Sprintf(`namespace=%q,pod=%q`, ns, pod) + `}`},
		}
	case "cluster":
		raw, err := v.trendsView(ctx, proxy, start, end, step)
		if err != nil {
			return nil, err
		}
		objOut := obj(raw)
		objOut["minutes"] = (end - start + 59) / 60
		return objOut, nil
	default:
		return nil, errors.New("不支持的监控曲线类型")
	}
	out := v.runRangeSet(ctx, proxy, defs, start, end, step)
	objOut := obj(out)
	objOut["minutes"] = (end - start + 59) / 60
	return objOut, nil
}
