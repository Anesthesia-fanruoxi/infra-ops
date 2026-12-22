package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	fsSelector = `fstype!~"tmpfs|devtmpfs|overlay|squashfs|autofs|proc|procfs|sysfs|cgroup2?|mqueue|hugetlbfs|debugfs|tracefs|fusectl|pstore|configfs|rpc_pipefs|nsfs|binfmt_misc|securityfs|selinuxfs|fuse.*|ramfs|rootfs",device!~"loop.*|ram.*|sr.*|fd.*|zram.*",mountpoint!~"/run(/.*)?|/var/lib/(docker|containerd|kubelet|etcd)(/.*)?|/snap(/.*)?"`
	rootFS     = `fstype!~"tmpfs|devtmpfs|overlay|squashfs|autofs|proc|procfs|sysfs|cgroup2?|mqueue|hugetlbfs|debugfs|tracefs|fusectl|pstore|configfs|rpc_pipefs|nsfs|binfmt_misc|securityfs|selinuxfs|fuse.*|ramfs|rootfs",device!~"loop.*|ram.*|sr.*|fd.*|zram.*",mountpoint="/"`
	// The bundled exporter runs in its own network namespace. Use kubelet's root counters.
	rootNet    = `job="cadvisor",id="/"`
	netFilter  = `interface!~"lo|veth.*|docker.*|br-.*|cali.*|cni.*|flannel.*|weave.*|tunl.*|kube-ipvs.*|virbr.*|vnet.*|tap.*|nlmon.*|dummy.*|ifb.*|vxlan.*|lxc.*"`
	diskFilter = `device=~"sd[a-z]+|vd[a-z]+|xvd[a-z]+|hd[a-z]+|nvme[0-9]+n[0-9]+|mmcblk[0-9]+"`
)

type namedExpr struct {
	name string
	expr string
}

func panelExpr(name, expr string) namedExpr {
	return namedExpr{name: name, expr: fmt.Sprintf(`label_set(%s,"panel",%q)`, expr, name)}
}

// runPanels 合并为一次查询以减少往返；仅在合并查询失败时回退逐项查询，避免单个指标错误拖垮整个视图。
func (v connection) runPanels(ctx context.Context, proxy string, exprs []namedExpr) (map[string][]vmPoint, []string) {
	if len(exprs) == 0 {
		return map[string][]vmPoint{}, nil
	}
	warnings := []string{}
	parts := make([]string, 0, len(exprs))
	for _, e := range exprs {
		parts = append(parts, e.expr)
	}
	points, err := v.vmInstant(ctx, proxy, strings.Join(parts, " or "))
	if err == nil {
		return groupPanels(points), warnings
	}
	if ctx.Err() != nil || strings.Contains(err.Error(), "超时") {
		return map[string][]vmPoint{}, []string{err.Error()}
	}
	// 合并查询失败（例如某个函数/标签不兼容）时逐项重试，保留可用指标。
	out := map[string][]vmPoint{}
	for _, e := range exprs {
		rows, itemErr := v.vmInstant(ctx, proxy, e.expr)
		if itemErr != nil {
			warnings = append(warnings, e.name+" 查询失败："+itemErr.Error())
			continue
		}
		out[e.name] = rows
	}
	if len(out) == 0 {
		warnings = append(warnings, "监控查询失败："+err.Error())
	}
	return out, warnings
}

func groupPanels(points []vmPoint) map[string][]vmPoint {
	out := map[string][]vmPoint{}
	for _, p := range points {
		if !p.Valid {
			continue
		}
		key := p.Metric["panel"]
		if key == "" {
			continue
		}
		out[key] = append(out[key], p)
	}
	return out
}

func fptr(v float64) *float64 { return &v }

func appendUnique(list []string, item string) []string {
	for _, existing := range list {
		if existing == item {
			return list
		}
	}
	return append(list, item)
}
func ratioPtr(part, whole float64, hasPart, hasWhole bool) *float64 {
	if !hasPart || !hasWhole || whole <= 0 {
		return nil
	}
	value := part / whole * 100
	if value != value || value > 1e12 || value < -1e12 {
		return nil
	}
	return &value
}

func (v connection) monitorMetrics(ctx context.Context, proxy, view string, q map[string]string) (any, error) {
	switch view {
	case "namespaces":
		ns := q["namespace"]
		if !valid.MatchString(ns) || len(ns) > 63 {
			return nil, fmt.Errorf("请选择有效的命名空间")
		}
		return v.namespaceView(ctx, proxy, ns), nil
	case "overview":
		return v.overviewView(ctx, proxy)
	case "nodes":
		return v.nodesView(ctx, proxy)
	case "node":
		name := q["node"]
		if name == "" || !valid.MatchString(name) {
			return nil, errors.New("请选择有效的节点")
		}
		return v.nodeDetailView(ctx, proxy, name)
	case "workloads":
		return v.workloadsView(ctx, proxy)
	case "containers":
		return v.containersView(ctx, proxy)
	case "disk":
		return v.diskView(ctx, proxy)
	case "network":
		return v.networkView(ctx, proxy)
	case "topology":
		return v.topologyView(ctx, proxy)
	case "pvc":
		return v.pvcView(ctx, proxy)
	case "overcommit":
		return v.overcommitView(ctx, proxy)
	default:
		return nil, errors.New("不支持的监控视图")
	}
}

// ---------- 概览 ----------

func (v connection) overviewView(ctx context.Context, proxy string) (any, error) {
	panels, err := v.dashboard(ctx, proxy)
	if err != nil {
		return nil, err
	}
	result := object{
		"checked":  0,
		"summary":  object{},
		"nodes":    []object{},
		"top":      object{},
		"abnormal": object{},
	}
	// 节点视图
	nodeMap := map[string]object{}
	ensure := func(name string) object {
		if row, ok := nodeMap[name]; ok {
			return row
		}
		row := object{"name": name}
		nodeMap[name] = row
		return row
	}
	for _, key := range []string{"ready", "cpu", "memory", "memTotal", "memAvail", "cores", "load", "uptime", "pods", "podsAlloc", "diskPct", "diskSize", "diskAvail", "rx", "tx", "capacity", "alloc", "requests", "limits", "certExpiry"} {
		for _, row := range panelRows(panels, key) {
			name := str(row["node"])
			if name == "" {
				continue
			}
			target := ensure(name)
			switch key {
			case "capacity", "alloc", "requests", "limits":
				res := str(row["resource"])
				if res == "" {
					continue
				}
				nested := obj(target[key])
				if nested == nil {
					nested = object{}
					target[key] = nested
				}
				nested[res] = row["value"]
			default:
				target[key] = row["value"]
			}
		}
	}
	nodes := make([]object, 0, len(nodeMap))
	readyCount := 0
	for _, row := range nodeMap {
		ready := false
		if value, ok := row["ready"].(float64); ok {
			ready = value >= 1
		}
		row["ready"] = ready
		if ready {
			readyCount++
		}
		nodes = append(nodes, row)
	}
	sort.Slice(nodes, func(i, j int) bool {
		return fmt.Sprint(nodes[i]["name"]) < fmt.Sprint(nodes[j]["name"])
	})

	phase := map[string]float64{}
	phaseKnown := false
	for _, row := range panelRows(panels, "phase") {
		if v, ok := row["value"].(float64); ok {
			name := str(row["phase"])
			if name != "" {
				phase[name] = v
				phaseKnown = true
			}
		}
	}
	podTotal := 0.0
	for _, value := range phase {
		podTotal += value
	}
	restarts := 0.0
	restartsKnown := false
	if rows := panelRows(panels, "restarts"); len(rows) > 0 {
		if value, ok := rows[0]["value"].(float64); ok {
			restarts = value
			restartsKnown = true
		}
	}
	// CPU / 内存汇总
	cpuPct, cpuTotalCores, cpuAlloc, cpuPctKnown := 0.0, 0.0, 0.0, false
	cpuWeighted, cpuWeight := 0.0, 0.0
	for _, row := range nodes {
		if pct, ok := row["cpu"].(float64); ok {
			cpuPctKnown = true
			if cores, ok := row["cores"].(float64); ok && cores > 0 {
				cpuWeighted += pct * cores
				cpuWeight += cores
			}
		}
		if cores, ok := row["cores"].(float64); ok {
			cpuTotalCores += cores
		}
		if alloc := obj(row["alloc"]); alloc != nil {
			if value, ok := alloc["cpu"].(float64); ok {
				cpuAlloc += value
			}
		}
	}
	if cpuWeight > 0 {
		cpuPct = cpuWeighted / cpuWeight
	} else if cpuPctKnown && len(nodes) > 0 {
		sum := 0.0
		count := 0
		for _, row := range nodes {
			if pct, ok := row["cpu"].(float64); ok {
				sum += pct
				count++
			}
		}
		if count > 0 {
			cpuPct = sum / float64(count)
		}
	}
	memTotal, memAvail, memAlloc := 0.0, 0.0, 0.0
	memKnown := false
	for _, row := range nodes {
		if value, ok := row["memTotal"].(float64); ok {
			memTotal += value
			memKnown = true
		}
		if value, ok := row["memAvail"].(float64); ok {
			memAvail += value
		}
		if alloc := obj(row["alloc"]); alloc != nil {
			if value, ok := alloc["memory"].(float64); ok {
				memAlloc += value
			}
		}
	}
	memUsed := 0.0
	memPct := 0.0
	if memTotal > 0 {
		memUsed = memTotal - memAvail
		memPct = memUsed / memTotal * 100
	}
	diskSize, diskAvail := 0.0, 0.0
	diskKnown := false
	for _, row := range nodes {
		if value, ok := row["diskSize"].(float64); ok && value > 0 {
			diskSize += value
			diskKnown = true
		}
		if value, ok := row["diskAvail"].(float64); ok {
			diskAvail += value
		}
	}
	diskUsed := 0.0
	diskPct := 0.0
	if diskSize > 0 {
		diskUsed = diskSize - diskAvail
		diskPct = diskUsed / diskSize * 100
	}
	rxBps, txBps := 0.0, 0.0
	rxKnown, txKnown := false, false
	for _, row := range nodes {
		if value, ok := row["rx"].(float64); ok {
			rxBps += value
			rxKnown = true
		}
		if value, ok := row["tx"].(float64); ok {
			txBps += value
			txKnown = true
		}
	}
	// PVC
	pvcCap, pvcUsed, pvcAvail := 0.0, 0.0, 0.0
	pvcStats, pvcUsedKnown, pvcCapKnown := 0, false, false
	for _, row := range panelRows(panels, "volumeSize") {
		if value, ok := row["value"].(float64); ok && value > 0 {
			pvcCap += value
			pvcStats++
			pvcCapKnown = true
		}
	}
	for _, row := range panelRows(panels, "volumeUsed") {
		if value, ok := row["value"].(float64); ok {
			pvcUsed += value
			pvcUsedKnown = true
		}
	}
	for _, row := range panelRows(panels, "volumeAvail") {
		if value, ok := row["value"].(float64); ok {
			pvcAvail += value
		}
	}
	pvcPct := ratioPtr(pvcUsed, pvcCap, pvcUsedKnown && pvcCapKnown, pvcCap > 0)

	summary := object{
		"nodes": object{"total": len(nodes), "ready": readyCount, "notReady": len(nodes) - readyCount},
		"pods": object{
			"total":   podTotal,
			"running": phase["Running"],
			"pending": phase["Pending"],
			"failed":  phase["Failed"],
			"unknown": phase["Unknown"],
			"known":   phaseKnown,
		},
		"cpu": object{
			"usagePct":    nullableFloat(cpuPct, cpuPctKnown && len(nodes) > 0),
			"cores":       cpuTotalCores,
			"allocatable": cpuAlloc,
			"usageCores":  nullableFloat(cpuPct/100*cpuAlloc, cpuPctKnown && cpuAlloc > 0),
			"hasUsage":    cpuPctKnown && len(nodes) > 0,
		},
		"memory": object{
			"usagePct":    nullableFloat(memPct, memKnown && memTotal > 0),
			"totalBytes":  memTotal,
			"allocatable": memAlloc,
			"usedBytes":   memUsed,
			"availBytes":  memAvail,
			"hasUsage":    memKnown && memTotal > 0,
		},
		"disk": object{
			"usagePct":   nullableFloat(diskPct, diskKnown),
			"totalBytes": diskSize,
			"usedBytes":  diskUsed,
			"availBytes": diskAvail,
			"hasUsage":   diskKnown,
		},
		"network": object{
			"rxBps":   nullableFloat(rxBps, rxKnown),
			"txBps":   nullableFloat(txBps, txKnown),
			"hasData": rxKnown || txKnown,
		},
		"pvc": object{
			"withStats": pvcStats,
			"capacity":  pvcCap,
			"used":      pvcUsed,
			"available": pvcAvail,
			"usagePct":  pvcPct,
			"hasStats":  pvcStats > 0,
		},
		"restarts1h": nullableFloat(restarts, restartsKnown),
	}
	result["summary"] = summary
	result["nodes"] = nodes
	result["checked"] = time.Now().Unix()

	topCPU := []object{}
	for _, row := range panelRows(panels, "podCPU") {
		topCPU = append(topCPU, object{"namespace": row["namespace"], "pod": row["pod"], "value": row["value"], "unit": "m"})
	}
	sortRowsDesc(topCPU, "value")
	if len(topCPU) > 10 {
		topCPU = topCPU[:10]
	}
	topMem := []object{}
	for _, row := range panelRows(panels, "podMemory") {
		topMem = append(topMem, object{"namespace": row["namespace"], "pod": row["pod"], "value": row["value"], "unit": "MiB"})
	}
	sortRowsDesc(topMem, "value")
	if len(topMem) > 10 {
		topMem = topMem[:10]
	}
	topDisk := []object{}
	for _, row := range panelRows(panels, "diskTop") {
		topDisk = append(topDisk, object{"node": row["node"], "device": row["device"], "mountpoint": row["mountpoint"], "value": row["value"], "unit": "%"})
	}
	sortRowsDesc(topDisk, "value")
	if len(topDisk) > 10 {
		topDisk = topDisk[:10]
	}
	netMap := map[string]map[string]float64{}
	ensureNet := func(name string) map[string]float64 {
		if netMap[name] == nil {
			netMap[name] = map[string]float64{}
		}
		return netMap[name]
	}
	for _, row := range panelRows(panels, "rxTop") {
		name := str(row["node"])
		if name == "" {
			continue
		}
		ensureNet(name)["rx"] = ptrValue(row["value"])
	}
	for _, row := range panelRows(panels, "txTop") {
		name := str(row["node"])
		if name == "" {
			continue
		}
		ensureNet(name)["tx"] = ptrValue(row["value"])
	}
	topNet := []object{}
	for name, item := range netMap {
		topNet = append(topNet, object{"node": name, "rxBps": item["rx"], "txBps": item["tx"], "value": item["rx"] + item["tx"], "unit": "B/s"})
	}
	sortRowsDesc(topNet, "value")
	if len(topNet) > 10 {
		topNet = topNet[:10]
	}
	topRestart := []object{}
	for _, row := range panelRows(panels, "restart") {
		topRestart = append(topRestart, object{"namespace": row["namespace"], "pod": row["pod"], "value": row["value"]})
	}
	sortRowsDesc(topRestart, "value")
	result["top"] = object{"cpu": topCPU, "memory": topMem, "disk": topDisk, "network": topNet, "restarts": topRestart}

	abnormalPods := []object{}
	seenPods := map[string]bool{}
	for _, row := range append(panelRows(panels, "abnormal"), panelRows(panels, "waiting")...) {
		key := fmt.Sprint(row["namespace"]) + "/" + fmt.Sprint(row["pod"])
		if seenPods[key] {
			continue
		}
		seenPods[key] = true
		abnormalPods = append(abnormalPods, object{
			"namespace": row["namespace"], "pod": row["pod"],
			"phase": row["phase"], "reason": row["reason"], "value": row["value"],
		})
	}
	abnormalNodes := []object{}
	for _, row := range nodes {
		if ready, ok := row["ready"].(bool); ok && !ready {
			abnormalNodes = append(abnormalNodes, object{"node": row["name"], "reason": "NotReady"})
		}
	}
	abnormal := object{"pods": abnormalPods, "nodes": abnormalNodes, "workloads": []object{}}
	warnings := []string{}
	if workloads, wErr := v.controllerOverview(ctx, proxy); wErr == nil {
		if data, ok := workloads.(object); ok {
			if rows, ok := data["workloads"].([]object); ok {
				bad := []object{}
				for _, row := range rows {
					if ready, ok := row["abnormal"].(bool); ok && ready {
						bad = append(bad, row)
					}
				}
				abnormal["workloads"] = bad
			}
			if ws, ok := data["warnings"].([]string); ok {
				warnings = append(warnings, ws...)
			}
		}
	} else {
		warnings = append(warnings, "工作负载状态查询失败："+wErr.Error())
	}
	if over, oErr := v.overcommitView(ctx, proxy); oErr == nil {
		if data, ok := over.(object); ok {
			result["overcommit"] = data["cluster"]
			if notes, ok := data["notes"].([]string); ok {
				result["notes"] = notes
			}
		}
	} else {
		warnings = append(warnings, "资源超分计算失败："+oErr.Error())
	}
	result["abnormal"] = abnormal
	result["warnings"] = warnings
	return result, nil
}

func panelRows(panel map[string][]object, key string) []object {
	return panel[key]
}

func ptrFloat(v any) *float64 {
	if f, ok := v.(float64); ok {
		return &f
	}
	return nil
}
func ptrValue(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}
func nullableFloat(v float64, ok bool) *float64 {
	if !ok || v != v || v > 1e300 || v < -1e300 {
		return nil
	}
	return &v
}
func sortRowsDesc(rows []object, key string) {
	sort.SliceStable(rows, func(i, j int) bool {
		return ptrValue(rows[i][key]) > ptrValue(rows[j][key])
	})
}

// ---------- 节点 ----------

func nodePanelExprs() []namedExpr {
	base := `job="node-exporter"`
	return []namedExpr{
		panelExpr("ready", `max by(node)(kube_node_status_condition{condition="Ready",status="true"})`),
		panelExpr("cpu", `100*(1-avg by(node)(rate(node_cpu_seconds_total{`+base+`,mode="idle"}[2m])))`),
		panelExpr("memory", `100*(1-max by(node)(node_memory_MemAvailable_bytes{`+base+`})/max by(node)(node_memory_MemTotal_bytes{`+base+`}))`),
		panelExpr("memTotal", `max by(node)(node_memory_MemTotal_bytes{`+base+`})`),
		panelExpr("memAvail", `max by(node)(node_memory_MemAvailable_bytes{`+base+`})`),
		panelExpr("cores", `count by(node)(node_cpu_seconds_total{`+base+`,mode="idle"})`),
		panelExpr("load1", `max by(node)(node_load1{`+base+`})`),
		panelExpr("load5", `max by(node)(node_load5{`+base+`})`),
		panelExpr("load15", `max by(node)(node_load15{`+base+`})`),
		panelExpr("uptime", `max by(node)(time()-node_boot_time_seconds{`+base+`})`),
		panelExpr("pods", `count by(node)(kube_pod_info{node!=""})`),
		panelExpr("podsAlloc", `max by(node)(kube_node_status_allocatable{resource="pods"})`),
		panelExpr("capacity", `max by(node,resource)(kube_node_status_capacity{resource=~"cpu|memory"})`),
		panelExpr("alloc", `max by(node,resource)(kube_node_status_allocatable{resource=~"cpu|memory"})`),
		panelExpr("requests", `sum by(node,resource)(kube_pod_container_resource_requests{node!="",resource=~"cpu|memory"} and on(namespace,pod) (kube_pod_status_phase{phase=~"Running|Pending"} == 1))`),
		panelExpr("limits", `sum by(node,resource)(kube_pod_container_resource_limits{node!="",resource=~"cpu|memory"} and on(namespace,pod) (kube_pod_status_phase{phase=~"Running|Pending"} == 1))`),
		panelExpr("diskPct", `100*(1-max by(node)(node_filesystem_avail_bytes{`+base+`,`+rootFS+`})/max by(node)(node_filesystem_size_bytes{`+base+`,`+rootFS+`}))`),
		panelExpr("rx", `sum by(node)(rate(container_network_receive_bytes_total{`+rootNet+`,`+netFilter+`}[2m]))`),
		panelExpr("tx", `sum by(node)(rate(container_network_transmit_bytes_total{`+rootNet+`,`+netFilter+`}[2m]))`),
		panelExpr("diskRead", `sum by(node)(rate(node_disk_read_bytes_total{`+base+`,`+diskFilter+`}[2m]))`),
		panelExpr("diskWrite", `sum by(node)(rate(node_disk_written_bytes_total{`+base+`,`+diskFilter+`}[2m]))`),
		panelExpr("cpuPressure", `avg by(node)(rate(node_pressure_cpu_waiting_seconds_total{`+base+`}[2m]))*100`),
		panelExpr("memPressure", `avg by(node)(rate(node_pressure_memory_stalled_seconds_total{`+base+`}[2m]))*100`),
		panelExpr("ioPressure", `avg by(node)(rate(node_pressure_io_stalled_seconds_total{`+base+`}[2m]))*100`),
		panelExpr("certExpiry", `max by(node)(kubelet_cert_expiry_timestamp_seconds)`),
	}
}

func (v connection) nodesView(ctx context.Context, proxy string) (any, error) {
	panels, warnings := v.runPanels(ctx, proxy, nodePanelExprs())
	nodes := map[string]object{}
	ensure := func(name string) object {
		if row, ok := nodes[name]; ok {
			return row
		}
		row := object{"name": name}
		nodes[name] = row
		return row
	}
	for key, rows := range panels {
		for _, p := range rows {
			name := p.Metric["node"]
			if name == "" {
				continue
			}
			row := ensure(name)
			switch key {
			case "capacity", "alloc", "requests", "limits":
				res := p.Metric["resource"]
				if res == "" {
					continue
				}
				nested := obj(row[key])
				if nested == nil {
					nested = object{}
					row[key] = nested
				}
				nested[res] = p.Value
			default:
				row[key] = p.Value
			}
		}
	}
	out := make([]object, 0, len(nodes))
	for _, row := range nodes {
		if ready, ok := row["ready"].(float64); ok {
			row["ready"] = ready >= 1
		} else {
			row["ready"] = nil
		}
		if total, ok := row["memTotal"].(float64); ok {
			if avail, ok := row["memAvail"].(float64); ok {
				row["memUsed"] = total - avail
			}
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i]["name"]) < fmt.Sprint(out[j]["name"]) })
	return object{"nodes": out, "warnings": warnings}, nil
}

func (v connection) nodeDetailView(ctx context.Context, proxy, node string) (any, error) {
	panels, warnings := v.runPanels(ctx, proxy, nodePanelExprs())
	var summary object
	for key, rows := range panels {
		for _, p := range rows {
			if p.Metric["node"] != node {
				continue
			}
			switch key {
			case "capacity", "alloc", "requests", "limits":
				res := p.Metric["resource"]
				if res == "" {
					continue
				}
				if summary == nil {
					summary = object{}
				}
				nested := obj(summary[key])
				if nested == nil {
					nested = object{}
					summary[key] = nested
				}
				nested[res] = p.Value
			default:
				if summary == nil {
					summary = object{}
				}
				summary[key] = p.Value
			}
		}
	}
	if summary == nil {
		summary = object{}
	}
	summary["name"] = node
	if ready, ok := summary["ready"].(float64); ok {
		summary["ready"] = ready >= 1
	} else {
		summary["ready"] = nil
	}
	if total, ok := summary["memTotal"].(float64); ok {
		if avail, ok := summary["memAvail"].(float64); ok {
			summary["memUsed"] = total - avail
		}
	}
	// 仅查询当前节点的文件系统、磁盘与网卡明细。
	expressions := []namedExpr{
		panelExpr("fsSize", fmt.Sprintf(`max by(node,device,mountpoint,fstype)(node_filesystem_size_bytes{job="node-exporter",node=%q,%s})`, node, fsSelector)),
		panelExpr("fsAvail", fmt.Sprintf(`max by(node,device,mountpoint,fstype)(node_filesystem_avail_bytes{job="node-exporter",node=%q,%s})`, node, fsSelector)),
		panelExpr("fsInodes", fmt.Sprintf(`max by(node,device,mountpoint,fstype)(node_filesystem_files{job="node-exporter",node=%q,%s})`, node, fsSelector)),
		panelExpr("fsInodesFree", fmt.Sprintf(`max by(node,device,mountpoint,fstype)(node_filesystem_files_free{job="node-exporter",node=%q,%s})`, node, fsSelector)),
		panelExpr("diskRead", fmt.Sprintf(`rate(node_disk_read_bytes_total{job="node-exporter",node=%q,%s}[2m])`, node, diskFilter)),
		panelExpr("diskWrite", fmt.Sprintf(`rate(node_disk_written_bytes_total{job="node-exporter",node=%q,%s}[2m])`, node, diskFilter)),
		panelExpr("diskReadOps", fmt.Sprintf(`rate(node_disk_reads_completed_total{job="node-exporter",node=%q,%s}[2m])`, node, diskFilter)),
		panelExpr("diskWriteOps", fmt.Sprintf(`rate(node_disk_writes_completed_total{job="node-exporter",node=%q,%s}[2m])`, node, diskFilter)),
		panelExpr("diskUtil", fmt.Sprintf(`rate(node_disk_io_time_seconds_total{job="node-exporter",node=%q,%s}[2m])*100`, node, diskFilter)),
		panelExpr("diskAwait", fmt.Sprintf(`rate(node_disk_io_time_weighted_seconds_total{job="node-exporter",node=%q,%s}[2m])/clamp_min(rate(node_disk_reads_completed_total{job="node-exporter",node=%q,%s}[2m])+rate(node_disk_writes_completed_total{job="node-exporter",node=%q,%s}[2m]),0.001)*1000`, node, diskFilter, node, diskFilter, node, diskFilter)),
		panelExpr("netRx", fmt.Sprintf(`rate(container_network_receive_bytes_total{job="cadvisor",id="/",node=%q,%s}[2m])`, node, netFilter)),
		panelExpr("netTx", fmt.Sprintf(`rate(container_network_transmit_bytes_total{job="cadvisor",id="/",node=%q,%s}[2m])`, node, netFilter)),
		panelExpr("netRxPkts", fmt.Sprintf(`rate(container_network_receive_packets_total{job="cadvisor",id="/",node=%q,%s}[2m])`, node, netFilter)),
		panelExpr("netTxPkts", fmt.Sprintf(`rate(container_network_transmit_packets_total{job="cadvisor",id="/",node=%q,%s}[2m])`, node, netFilter)),
		panelExpr("netRxErrs", fmt.Sprintf(`rate(container_network_receive_errors_total{job="cadvisor",id="/",node=%q,%s}[2m])`, node, netFilter)),
		panelExpr("netTxErrs", fmt.Sprintf(`rate(container_network_transmit_errors_total{job="cadvisor",id="/",node=%q,%s}[2m])`, node, netFilter)),
		panelExpr("netRxDrop", fmt.Sprintf(`rate(container_network_receive_packets_dropped_total{job="cadvisor",id="/",node=%q,%s}[2m])`, node, netFilter)),
		panelExpr("netTxDrop", fmt.Sprintf(`rate(container_network_transmit_packets_dropped_total{job="cadvisor",id="/",node=%q,%s}[2m])`, node, netFilter)),
		panelExpr("tcp", fmt.Sprintf(`max by(node)(node_netstat_Tcp_CurrEstab{job="node-exporter",node=%q})`, node)),
	}
	detail, detailWarnings := v.runPanels(ctx, proxy, expressions)
	warnings = append(warnings, detailWarnings...)
	fs := buildFilesystems(detail)
	disks := buildDisks(detail)
	interfaces := buildInterfaces(detail)
	tcp := (*float64)(nil)
	if rows := detail["tcp"]; len(rows) > 0 {
		tcp = fptr(rows[0].Value)
	}
	return object{
		"node":        node,
		"summary":     summary,
		"filesystems": fs,
		"disks":       disks,
		"interfaces":  interfaces,
		"tcp":         tcp,
		"warnings":    warnings,
	}, nil
}

func buildFilesystems(panels map[string][]vmPoint) []object {
	type fsRow struct {
		node, device, mountpoint, fstype     string
		size, avail, files, filesFree        float64
		hasSize, hasAvail, hasFiles, hasFree bool
	}
	rows := map[string]*fsRow{}
	ensure := func(m map[string]string) *fsRow {
		key := m["node"] + "|" + m["device"] + "|" + m["mountpoint"]
		if r, ok := rows[key]; ok {
			return r
		}
		r := &fsRow{node: m["node"], device: m["device"], mountpoint: m["mountpoint"], fstype: m["fstype"]}
		rows[key] = r
		return r
	}
	for _, p := range panels["fsSize"] {
		r := ensure(p.Metric)
		r.size, r.hasSize = p.Value, true
	}
	for _, p := range panels["fsAvail"] {
		r := ensure(p.Metric)
		r.avail, r.hasAvail = p.Value, true
	}
	for _, p := range panels["fsInodes"] {
		r := ensure(p.Metric)
		r.files, r.hasFiles = p.Value, true
	}
	for _, p := range panels["fsInodesFree"] {
		r := ensure(p.Metric)
		r.filesFree, r.hasFree = p.Value, true
	}
	out := make([]object, 0, len(rows))
	for _, r := range rows {
		if r.node == "" || r.mountpoint == "" {
			continue
		}
		row := object{
			"node": r.node, "device": r.device, "mountpoint": r.mountpoint, "fstype": r.fstype,
			"hasStats": r.hasSize && r.hasAvail,
		}
		if r.hasSize && r.size > 0 {
			row["sizeBytes"] = r.size
			if r.hasAvail {
				used := r.size - r.avail
				if used < 0 {
					used = 0
				}
				row["availableBytes"] = r.avail
				row["usedBytes"] = used
				row["usedPct"] = used / r.size * 100
			}
		}
		if r.hasFiles && r.files > 0 && r.hasFree {
			inodeUsed := r.files - r.filesFree
			if inodeUsed < 0 {
				inodeUsed = 0
			}
			row["inodeTotal"] = r.files
			row["inodeUsed"] = inodeUsed
			row["inodeFree"] = r.filesFree
			row["inodePct"] = inodeUsed / r.files * 100
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		return ptrValue(out[i]["usedPct"]) > ptrValue(out[j]["usedPct"])
	})
	return out
}

func buildDisks(panels map[string][]vmPoint) []object {
	type diskRow struct {
		node, device string
		values       map[string]float64
	}
	rows := map[string]*diskRow{}
	ensure := func(m map[string]string) *diskRow {
		key := m["node"] + "|" + m["device"]
		if r, ok := rows[key]; ok {
			return r
		}
		r := &diskRow{node: m["node"], device: m["device"], values: map[string]float64{}}
		rows[key] = r
		return r
	}
	for _, key := range []string{"diskRead", "diskWrite", "diskReadOps", "diskWriteOps", "diskUtil", "diskAwait"} {
		for _, p := range panels[key] {
			ensure(p.Metric).values[key] = p.Value
		}
	}
	out := make([]object, 0, len(rows))
	for _, r := range rows {
		if r.node == "" || r.device == "" {
			continue
		}
		row := object{
			"node": r.node, "device": r.device,
			"readBps": r.values["diskRead"], "writeBps": r.values["diskWrite"],
			"readIOPS": r.values["diskReadOps"], "writeIOPS": r.values["diskWriteOps"],
			"iops":    r.values["diskReadOps"] + r.values["diskWriteOps"],
			"utilPct": r.values["diskUtil"], "awaitMs": r.values["diskAwait"],
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		return fmt.Sprint(out[i]["node"], out[i]["device"]) < fmt.Sprint(out[j]["node"], out[j]["device"])
	})
	return out
}

func networkErrorRates(row object) {
	for _, k := range []string{"rxErrs", "txErrs", "rxDrops", "txDrops"} {
		if row[k] == nil {
			return
		}
	}
	errors := ptrValue(row["rxErrs"]) + ptrValue(row["txErrs"]) + ptrValue(row["rxDrops"]) + ptrValue(row["txDrops"])
	row["errorRateBps"] = errors
	packets := ptrValue(row["rxPkts"]) + ptrValue(row["txPkts"])
	if packets > 0 && row["rxPkts"] != nil && row["txPkts"] != nil {
		row["errorPct"] = errors / packets * 100
	}
}

func buildInterfaces(panels map[string][]vmPoint) []object {
	type iface struct {
		node, device string
		values       map[string]float64
	}
	rows := map[string]*iface{}
	ensure := func(m map[string]string) *iface {
		device := m["interface"]
		if device == "" {
			device = m["device"]
		}
		key := m["node"] + "|" + device
		if r, ok := rows[key]; ok {
			return r
		}
		r := &iface{node: m["node"], device: device, values: map[string]float64{}}
		rows[key] = r
		return r
	}
	for _, key := range []string{"netRx", "netTx", "netRxPkts", "netTxPkts", "netRxErrs", "netTxErrs", "netRxDrop", "netTxDrop"} {
		for _, p := range panels[key] {
			ensure(p.Metric).values[key] = p.Value
		}
	}
	out := make([]object, 0, len(rows))
	for _, r := range rows {
		if r.node == "" || r.device == "" {
			continue
		}
		row := object{"node": r.node, "device": r.device}
		for key, field := range map[string]string{"netRx": "rxBps", "netTx": "txBps", "netRxPkts": "rxPkts", "netTxPkts": "txPkts", "netRxErrs": "rxErrs", "netTxErrs": "txErrs", "netRxDrop": "rxDrops", "netTxDrop": "txDrops"} {
			if v, ok := r.values[key]; ok {
				row[field] = v
			}
		}
		networkErrorRates(row)
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		return fmt.Sprint(out[i]["node"], out[i]["device"]) < fmt.Sprint(out[j]["node"], out[j]["device"])
	})
	return out
}

// ---------- 工作负载 ----------

func (v connection) workloadsView(ctx context.Context, proxy string) (any, error) {
	result, err := v.controllerOverview(ctx, proxy)
	if err != nil {
		return nil, err
	}
	data := result.(object)
	rows := data["workloads"].([]object)
	if len(rows) == 0 {
		return data, nil
	}
	// One batched query for the whole page, independent of the number of cards.
	queries := append(podResourceQueries(`namespace!=""`),
		panelExpr("podOwner", `max by(namespace,pod,owner_kind,owner_name)(kube_pod_owner{owner_is_controller="true"})`),
		panelExpr("rsOwner", `max by(namespace,replicaset,owner_kind,owner_name)(kube_replicaset_owner{owner_is_controller="true"})`))
	panels, warnings := v.runPanels(ctx, proxy, queries)
	data["warnings"] = append(data["warnings"].([]string), warnings...)
	attachWorkloadPods(rows, panels)
	return data, nil
}

func attachWorkloadPods(rows []object, panels map[string][]vmPoint) {
	owners, _ := podControllerOwners(panels)
	index := map[string]object{}
	for _, w := range rows {
		index[str(w["kind"])+"/"+str(w["namespace"])+"/"+str(w["name"])] = w
		w["pods"] = []object{}
	}
	for _, pod := range namespacePods(panels) {
		ns := str(pod["namespace"])
		owner := owners[ns+"/"+str(pod["pod"])]
		w := index[owner.kind+"/"+ns+"/"+owner.name]
		if w == nil {
			continue
		}
		w["pods"] = append(w["pods"].([]object), pod)
		if pod["phase"] == "Succeeded" || pod["phase"] == "Failed" {
			continue
		}
		w["activePods"] = ptrValue(w["activePods"]) + 1
		if ptrValue(pod["containers"]) == 0 {
			w["unknownContainers"] = true
		}
		for _, field := range []string{"cpu", "memory", "cpuRequest", "memoryRequest", "cpuLimit", "memoryLimit", "containers", "cpuBound", "memoryBound"} {
			if value, ok := pod[field].(float64); ok {
				w[field] = ptrValue(w[field]) + value
				if field == "cpu" || field == "memory" {
					w[field+"Samples"] = ptrValue(w[field+"Samples"]) + 1
				}
			}
		}
	}
}

func (v connection) controllerOverview(ctx context.Context, proxy string) (any, error) {
	exprs := []namedExpr{
		panelExpr("deployDesired", `max by(namespace,deployment)(kube_deployment_spec_replicas)`),
		panelExpr("deployReady", `max by(namespace,deployment)(kube_deployment_status_replicas_ready)`),
		panelExpr("deployAvailable", `max by(namespace,deployment)(kube_deployment_status_replicas_available)`),
		panelExpr("deployUpdated", `max by(namespace,deployment)(kube_deployment_status_replicas_updated)`),
		panelExpr("deployReplicas", `max by(namespace,deployment)(kube_deployment_status_replicas)`),
		panelExpr("deployPaused", `max by(namespace,deployment)(kube_deployment_spec_paused)`),
		panelExpr("stsDesired", `max by(namespace,statefulset)(kube_statefulset_replicas)`),
		panelExpr("stsReady", `max by(namespace,statefulset)(kube_statefulset_status_replicas_ready)`),
		panelExpr("stsCurrent", `max by(namespace,statefulset)(kube_statefulset_status_replicas_current)`),
		panelExpr("stsUpdated", `max by(namespace,statefulset)(kube_statefulset_status_replicas_updated)`),
		panelExpr("dsDesired", `max by(namespace,daemonset)(kube_daemonset_status_desired_number_scheduled)`),
		panelExpr("dsReady", `max by(namespace,daemonset)(kube_daemonset_status_number_ready)`),
		panelExpr("dsAvailable", `max by(namespace,daemonset)(kube_daemonset_status_number_available)`),
		panelExpr("dsMisscheduled", `max by(namespace,daemonset)(kube_daemonset_status_number_misscheduled)`),
		panelExpr("dsCurrent", `max by(namespace,daemonset)(kube_daemonset_status_current_number_scheduled)`),
		panelExpr("restartTop", `sum by(namespace,pod)(increase(kube_pod_container_status_restarts_total[1h])) > 0`),
		panelExpr("waitingTop", `max by(namespace,pod,reason)(kube_pod_container_status_waiting_reason{reason!="ContainerCreating",reason!="PodInitializing"}) > 0`),
		panelExpr("abnormalTop", `max by(namespace,pod,phase)(kube_pod_status_phase{phase=~"Pending|Failed|Unknown"}) > 0`),
	}
	panels, warnings := v.runPanels(ctx, proxy, exprs)
	type workload struct {
		Kind, Namespace, Name string
		Values                map[string]float64
	}
	rows := map[string]*workload{}
	ensure := func(kind, ns, name string) *workload {
		key := kind + "/" + ns + "/" + name
		if w, ok := rows[key]; ok {
			return w
		}
		w := &workload{Kind: kind, Namespace: ns, Name: name, Values: map[string]float64{}}
		rows[key] = w
		return w
	}
	mapping := map[string][3]string{
		"deployDesired": {"Deployment", "namespace", "deployment"}, "deployReady": {"Deployment", "namespace", "deployment"},
		"deployAvailable": {"Deployment", "namespace", "deployment"}, "deployUpdated": {"Deployment", "namespace", "deployment"},
		"deployReplicas": {"Deployment", "namespace", "deployment"}, "deployPaused": {"Deployment", "namespace", "deployment"},
		"stsDesired": {"StatefulSet", "namespace", "statefulset"}, "stsReady": {"StatefulSet", "namespace", "statefulset"},
		"stsCurrent": {"StatefulSet", "namespace", "statefulset"}, "stsUpdated": {"StatefulSet", "namespace", "statefulset"},
		"dsDesired": {"DaemonSet", "namespace", "daemonset"}, "dsReady": {"DaemonSet", "namespace", "daemonset"},
		"dsAvailable": {"DaemonSet", "namespace", "daemonset"}, "dsMisscheduled": {"DaemonSet", "namespace", "daemonset"},
		"dsCurrent": {"DaemonSet", "namespace", "daemonset"},
	}
	for panel, item := range mapping {
		for _, p := range panels[panel] {
			ns, name := p.Metric[item[1]], p.Metric[item[2]]
			if ns == "" || name == "" {
				continue
			}
			ensure(item[0], ns, name).Values[panel] = p.Value
		}
	}
	out := make([]object, 0, len(rows))
	for _, w := range rows {
		row := object{"kind": w.Kind, "namespace": w.Namespace, "name": w.Name}
		switch w.Kind {
		case "Deployment":
			desired := w.Values["deployDesired"]
			ready := w.Values["deployReady"]
			paused := w.Values["deployPaused"] >= 1
			row["desired"] = desired
			row["ready"] = ready
			row["available"] = w.Values["deployAvailable"]
			row["updated"] = w.Values["deployUpdated"]
			row["replicas"] = w.Values["deployReplicas"]
			row["paused"] = paused
			row["abnormal"] = desired > 0 && (ready < desired || paused)
			if desired == 0 {
				row["state"] = "idle"
			} else if ready >= desired {
				row["state"] = "ready"
			} else {
				row["state"] = "warn"
			}
		case "StatefulSet":
			desired := w.Values["stsDesired"]
			ready := w.Values["stsReady"]
			row["desired"] = desired
			row["ready"] = ready
			row["current"] = w.Values["stsCurrent"]
			row["updated"] = w.Values["stsUpdated"]
			row["abnormal"] = desired > 0 && ready < desired
			if desired == 0 {
				row["state"] = "idle"
			} else if ready >= desired {
				row["state"] = "ready"
			} else {
				row["state"] = "warn"
			}
		case "DaemonSet":
			desired := w.Values["dsDesired"]
			ready := w.Values["dsReady"]
			row["desired"] = desired
			row["ready"] = ready
			row["available"] = w.Values["dsAvailable"]
			row["misscheduled"] = w.Values["dsMisscheduled"]
			row["current"] = w.Values["dsCurrent"]
			row["abnormal"] = ready < desired || w.Values["dsMisscheduled"] > 0
			if desired == 0 {
				row["state"] = "idle"
			} else if ready >= desired && w.Values["dsMisscheduled"] == 0 {
				row["state"] = "ready"
			} else {
				row["state"] = "warn"
			}
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		ai, _ := out[i]["abnormal"].(bool)
		aj, _ := out[j]["abnormal"].(bool)
		if ai != aj {
			return ai
		}
		return fmt.Sprint(out[i]["kind"], out[i]["namespace"], out[i]["name"]) < fmt.Sprint(out[j]["kind"], out[j]["namespace"], out[j]["name"])
	})
	restartRows := []object{}
	for _, p := range panels["restartTop"] {
		restartRows = append(restartRows, object{"namespace": p.Metric["namespace"], "pod": p.Metric["pod"], "value": p.Value})
	}
	sortRowsDesc(restartRows, "value")
	waitingRows := []object{}
	for _, p := range panels["waitingTop"] {
		waitingRows = append(waitingRows, object{"namespace": p.Metric["namespace"], "pod": p.Metric["pod"], "reason": p.Metric["reason"], "value": p.Value})
	}
	abnormalPods := []object{}
	for _, p := range panels["abnormalTop"] {
		abnormalPods = append(abnormalPods, object{"namespace": p.Metric["namespace"], "pod": p.Metric["pod"], "phase": p.Metric["phase"], "value": p.Value})
	}
	summary := map[string]int{"total": len(out), "abnormal": 0}
	for _, row := range out {
		if bad, _ := row["abnormal"].(bool); bad {
			summary["abnormal"]++
		}
	}
	return object{
		"workloads": out, "summary": summary,
		"restartTop": restartRows, "waitingTop": waitingRows, "abnormalPods": abnormalPods,
		"warnings": warnings,
	}, nil
}

// ---------- 容器 ----------

func (v connection) containersView(ctx context.Context, proxy string) (any, error) {
	exprs := []namedExpr{
		panelExpr("contCPU", `sum by(namespace,pod,container)(rate(container_cpu_usage_seconds_total{job="cadvisor",pod!="",container!="",container!="POD"}[2m]))*1000`),
		panelExpr("contMem", `sum by(namespace,pod,container)(container_memory_working_set_bytes{job="cadvisor",pod!="",container!="",container!="POD"})/1048576`),

		panelExpr("requests", `max by(namespace,pod,container,resource,uid)(kube_pod_container_resource_requests{resource=~"cpu|memory"})`),
		panelExpr("limits", `max by(namespace,pod,container,resource,uid)(kube_pod_container_resource_limits{resource=~"cpu|memory"})`),
		panelExpr("qos", `max by(namespace,pod,qos_class,uid)(kube_pod_status_qos_class == 1)`),
		panelExpr("restarts", `sum by(namespace,pod,container)(increase(kube_pod_container_status_restarts_total[1h])) > 0`),
		panelExpr("waiting", `max by(namespace,pod,container,reason,uid)(kube_pod_container_status_waiting_reason{reason!~"ContainerCreating|PodInitializing"} > 0)`),
		panelExpr("terminated", `max by(namespace,pod,container,reason,uid)(kube_pod_container_status_last_terminated_reason{reason!="Completed"} > 0)`),
		panelExpr("exitTime", `max by(namespace,pod,container,uid)(kube_pod_container_status_last_terminated_timestamp > 0)`),
		panelExpr("currentExit", `max by(namespace,pod,container,reason,uid)(kube_pod_container_status_terminated_reason{reason!="Completed"} > 0)`),
		panelExpr("running", `max by(namespace,pod,container,uid)(kube_pod_container_status_running == 1)`),
	}
	panels, warnings := v.runPanels(ctx, proxy, exprs)
	containerRows := map[string]object{}
	ensure := func(ns, pod, container string) object {
		key := ns + "/" + pod + "/" + container
		if row, ok := containerRows[key]; ok {
			return row
		}
		row := object{"namespace": ns, "pod": pod, "container": container}
		containerRows[key] = row
		return row
	}
	for _, p := range panels["running"] {
		row := ensure(p.Metric["namespace"], p.Metric["pod"], p.Metric["container"])
		row["running"] = true
		row["uid"] = p.Metric["uid"]
	}
	for _, p := range panels["contCPU"] {
		row := ensure(p.Metric["namespace"], p.Metric["pod"], p.Metric["container"])
		row["cpuMilli"] = p.Value
	}
	for _, p := range panels["contMem"] {
		row := ensure(p.Metric["namespace"], p.Metric["pod"], p.Metric["container"])
		row["memoryMiB"] = p.Value
	}
	for _, p := range panels["restarts"] {
		row := ensure(p.Metric["namespace"], p.Metric["pod"], p.Metric["container"])
		row["restarts1h"] = p.Value
	}
	for _, p := range panels["waiting"] {
		row := ensure(p.Metric["namespace"], p.Metric["pod"], p.Metric["container"])
		if uid := p.Metric["uid"]; uid != "" {
			if str(row["uid"]) != "" && row["uid"] != uid {
				continue
			}
			row["uid"] = uid
		}
		row["waitingReason"] = p.Metric["reason"]
	}
	for _, p := range panels["currentExit"] {
		row := ensure(p.Metric["namespace"], p.Metric["pod"], p.Metric["container"])
		if uid := p.Metric["uid"]; uid != "" {
			if str(row["uid"]) != "" && row["uid"] != uid {
				continue
			}
			row["uid"] = uid
		}
		row["currentExit"] = p.Metric["reason"]
	}
	stampKey := func(p vmPoint) string {
		return p.Metric["namespace"] + "/" + p.Metric["pod"] + "/" + p.Metric["container"] + "/" + p.Metric["uid"]
	}
	stamps := map[string]float64{}
	for _, p := range panels["exitTime"] {
		stamps[stampKey(p)] = p.Value
	}
	now := time.Now().Unix()
	for _, p := range panels["terminated"] {
		if p.Metric["reason"] == "Completed" {
			continue
		}
		row := ensure(p.Metric["namespace"], p.Metric["pod"], p.Metric["container"])
		if uid := p.Metric["uid"]; uid != "" {
			if str(row["uid"]) != "" && row["uid"] != uid {
				continue
			}
			row["uid"] = uid
		}
		row["lastTerminatedReason"] = p.Metric["reason"]
		ts := int64(stamps[stampKey(p)])
		if ts > 0 {
			row["exitTime"] = ts
		}
		row["recentExit"] = ts > 0 && ts <= now && now-ts <= 3600
	}
	// Match the live Pod, including during controller rollouts.
	for panel, suffix := range map[string]string{"requests": "Request", "limits": "Limit"} {
		for _, point := range panels[panel] {
			m := point.Metric
			row := containerRows[m["namespace"]+"/"+m["pod"]+"/"+m["container"]]
			if row == nil || (str(row["uid"]) != "" && m["uid"] != "" && str(row["uid"]) != m["uid"]) {
				continue
			}
			switch m["resource"] {
			case "cpu":
				row["cpu"+suffix] = point.Value * 1000
			case "memory":
				row["memory"+suffix] = point.Value / 1048576
			}
		}
	}
	qos := map[string]string{}
	for _, point := range panels["qos"] {
		m := point.Metric
		qos[m["namespace"]+"/"+m["pod"]] = m["qos_class"]
	}
	containers := make([]object, 0, len(containerRows))
	for _, row := range containerRows {
		row["qos"] = qos[str(row["namespace"])+"/"+str(row["pod"])]
		containers = append(containers, row)
	}
	sort.Slice(containers, func(i, j int) bool {
		return ptrValue(containers[i]["cpuMilli"])+ptrValue(containers[i]["memoryMiB"])/1024 >
			ptrValue(containers[j]["cpuMilli"])+ptrValue(containers[j]["memoryMiB"])/1024
	})
	podRows := map[string]object{}
	// Rank after namespace selection, using the same snapshot as container details.
	for _, c := range containers {
		key := str(c["namespace"]) + "/" + str(c["pod"])
		for _, field := range []string{"cpuMilli", "memoryMiB"} {
			if value, ok := c[field].(float64); ok {
				if podRows[key] == nil {
					podRows[key] = object{"namespace": c["namespace"], "pod": c["pod"]}
				}
				podRows[key][field] = ptrValue(podRows[key][field]) + value
			}
		}
	}
	pods := make([]object, 0, len(podRows))
	for _, row := range podRows {
		pods = append(pods, row)
	}
	sort.Slice(pods, func(i, j int) bool { return ptrValue(pods[i]["cpuMilli"]) > ptrValue(pods[j]["cpuMilli"]) })
	abnormal := []object{}
	for _, row := range containers {
		for _, field := range []string{"waitingReason", "currentExit", "lastTerminatedReason"} {
			reason := str(row[field])
			if reason == "" || field == "lastTerminatedReason" && row["recentExit"] != true {
				continue
			}
			kind := "terminated"
			if field == "waitingReason" {
				kind = "waiting"
			}
			abnormal = append(abnormal, object{"type": kind, "namespace": row["namespace"], "pod": row["pod"], "container": row["container"], "reason": reason})
			break
		}
	}
	count := len(panels["contCPU"])
	return object{
		"containers": containers, "pods": pods, "abnormal": abnormal,
		"summary":  object{"containers": count, "runningStats": len(containers) > 0},
		"warnings": warnings,
	}, nil
}

// ---------- 磁盘 ----------

func (v connection) diskView(ctx context.Context, proxy string) (any, error) {
	base := `job="node-exporter"`
	exprs := []namedExpr{
		panelExpr("fsSize", `max by(node,device,mountpoint,fstype)(node_filesystem_size_bytes{`+base+`,`+fsSelector+`})`),
		panelExpr("fsAvail", `max by(node,device,mountpoint,fstype)(node_filesystem_avail_bytes{`+base+`,`+fsSelector+`})`),
		panelExpr("fsInodes", `max by(node,device,mountpoint,fstype)(node_filesystem_files{`+base+`,`+fsSelector+`})`),
		panelExpr("fsInodesFree", `max by(node,device,mountpoint,fstype)(node_filesystem_files_free{`+base+`,`+fsSelector+`})`),
		panelExpr("diskRead", `rate(node_disk_read_bytes_total{`+base+`,`+diskFilter+`}[2m])`),
		panelExpr("diskWrite", `rate(node_disk_written_bytes_total{`+base+`,`+diskFilter+`}[2m])`),
		panelExpr("diskReadOps", `rate(node_disk_reads_completed_total{`+base+`,`+diskFilter+`}[2m])`),
		panelExpr("diskWriteOps", `rate(node_disk_writes_completed_total{`+base+`,`+diskFilter+`}[2m])`),
		panelExpr("diskUtil", `rate(node_disk_io_time_seconds_total{`+base+`,`+diskFilter+`}[2m])*100`),
		panelExpr("diskAwait", `rate(node_disk_io_time_weighted_seconds_total{`+base+`,`+diskFilter+`}[2m])/clamp_min(rate(node_disk_reads_completed_total{`+base+`,`+diskFilter+`}[2m])+rate(node_disk_writes_completed_total{`+base+`,`+diskFilter+`}[2m]),0.001)*1000`),
	}
	panels, warnings := v.runPanels(ctx, proxy, exprs)
	fs := buildFilesystems(panels)
	disks := buildDisks(panels)
	var size, avail float64
	var hasSize bool
	for _, row := range fs {
		if s, ok := row["sizeBytes"].(float64); ok && s > 0 {
			size += s
			hasSize = true
			if a, ok := row["availableBytes"].(float64); ok {
				avail += a
			}
		}
	}
	used := size - avail
	var pct *float64
	if hasSize && size > 0 {
		pct = fptr(used / size * 100)
	}
	return object{
		"filesystems": fs, "disks": disks,
		"summary":  object{"totalBytes": size, "usedBytes": used, "availableBytes": avail, "usagePct": pct, "hasData": hasSize},
		"warnings": warnings,
	}, nil
}

// ---------- 网络 ----------

func (v connection) networkView(ctx context.Context, proxy string) (any, error) {
	base := `job="node-exporter"`
	exprs := []namedExpr{
		panelExpr("netRx", `rate(container_network_receive_bytes_total{`+rootNet+`,`+netFilter+`}[2m])`),
		panelExpr("netTx", `rate(container_network_transmit_bytes_total{`+rootNet+`,`+netFilter+`}[2m])`),
		panelExpr("netRxPkts", `rate(container_network_receive_packets_total{`+rootNet+`,`+netFilter+`}[2m])`),
		panelExpr("netTxPkts", `rate(container_network_transmit_packets_total{`+rootNet+`,`+netFilter+`}[2m])`),
		panelExpr("netRxErrs", `rate(container_network_receive_errors_total{`+rootNet+`,`+netFilter+`}[2m])`),
		panelExpr("netTxErrs", `rate(container_network_transmit_errors_total{`+rootNet+`,`+netFilter+`}[2m])`),
		panelExpr("netRxDrop", `rate(container_network_receive_packets_dropped_total{`+rootNet+`,`+netFilter+`}[2m])`),
		panelExpr("netTxDrop", `rate(container_network_transmit_packets_dropped_total{`+rootNet+`,`+netFilter+`}[2m])`),
		panelExpr("tcp", `max by(node)(node_netstat_Tcp_CurrEstab{`+base+`})`),
		panelExpr("networkMode", `max by(node,namespace,pod,host_network)(kube_pod_info)`),
		panelExpr("podRx", `sum by(node,namespace,pod)(rate(container_network_receive_bytes_total{job="cadvisor",namespace!="",pod!="",interface!~"lo"}[2m]))`),
		panelExpr("podTx", `sum by(node,namespace,pod)(rate(container_network_transmit_bytes_total{job="cadvisor",namespace!="",pod!="",interface!~"lo"}[2m]))`),
	}
	panels, warnings := v.runPanels(ctx, proxy, exprs)
	interfaces := buildInterfaces(panels)
	nodeMap := map[string]object{}
	for _, row := range interfaces {
		node := str(row["node"])
		if node == "" {
			continue
		}
		out, ok := nodeMap[node]
		if !ok {
			out = object{"node": node, "interfaces": []any{}}
			nodeMap[node] = out
		}
		out["interfaces"] = append(arr(out["interfaces"]), row)
		for _, key := range []string{"rxBps", "txBps", "rxPkts", "txPkts", "rxErrs", "txErrs", "rxDrops", "txDrops"} {
			if info, ok := row[key].(float64); ok {
				out[key] = ptrValue(out[key]) + info
			}
		}
	}
	for _, p := range panels["tcp"] {
		if out, ok := nodeMap[p.Metric["node"]]; ok {
			out["tcp"] = p.Value
		}
	}
	nodes := make([]object, 0, len(nodeMap))
	for _, row := range nodeMap {
		networkErrorRates(row)
		nodes = append(nodes, row)
	}
	sort.Slice(nodes, func(i, j int) bool { return fmt.Sprint(nodes[i]["node"]) < fmt.Sprint(nodes[j]["node"]) })
	missingNIC := len(interfaces) == 0
	podMap := map[string]object{}
	for panel, field := range map[string]string{"podRx": "rxBps", "podTx": "txBps"} {
		for _, p := range panels[panel] {
			node, ns, pod := p.Metric["node"], p.Metric["namespace"], p.Metric["pod"]
			key := node + "/" + ns + "/" + pod
			if podMap[key] == nil {
				podMap[key] = object{"node": node, "namespace": ns, "pod": pod}
			}
			podMap[key][field] = p.Value
		}
	}
	// hostNetwork Pods share interface counters. They cannot be attributed individually.
	modes := map[string]string{}
	for _, p := range panels["networkMode"] {
		m := p.Metric
		modes[m["node"]+"/"+m["namespace"]+"/"+m["pod"]] = m["host_network"]
	}
	shared, unknown := 0, 0
	pods := make([]object, 0, len(podMap))
	for key, row := range podMap {
		if modes[key] == "true" {
			shared++
			continue
		}
		if modes[key] != "false" {
			unknown++
			row["unknownNetwork"] = true
		}
		row["totalBps"] = ptrValue(row["rxBps"]) + ptrValue(row["txBps"])
		pods = append(pods, row)
		node := str(row["node"])
		out := nodeMap[node]
		if out == nil {
			out = object{"node": node, "interfaces": []object{}}
			nodeMap[node] = out
			nodes = append(nodes, out)
		}
		count, _ := out["podCount"].(int)
		out["podCount"] = count + 1
		if v, ok := row["rxBps"].(float64); ok {
			out["podRxBps"] = ptrValue(out["podRxBps"]) + v
		}
		if v, ok := row["txBps"].(float64); ok {
			out["podTxBps"] = ptrValue(out["podTxBps"]) + v
		}
	}
	sortRowsDesc(pods, "totalBps")
	// Apply the Top 20 in the UI after node and direction selection.
	summary := object{"nodes": len(nodes), "hasData": len(nodes) > 0, "shared": shared, "podCount": len(pods)}
	if unknown > 0 {
		warnings = append(warnings, fmt.Sprintf("%d 个 Pod 缺少网络模式标签，合计与排名可能包含宿主机流量。", unknown))
	}

	for _, node := range nodes {
		if node["rxBps"] == nil || node["txBps"] == nil {
			missingNIC = true
		}
		for _, k := range []string{"rxBps", "txBps", "errorRateBps"} {
			if v, ok := node[k].(float64); ok {
				summary[k] = ptrValue(summary[k]) + v
			}
		}
	}
	if missingNIC {
		warnings = append(warnings, "部分节点缺少 cAdvisor 根分组网卡样本，节点汇总可能不完整。请检查 kubelet /metrics/cadvisor 的 id=\"/\" 网络指标。")
	}
	return object{"nodes": nodes, "pods": pods, "summary": summary, "warnings": warnings}, nil
}

// ---------- PVC ----------

func parseQuantityBytes(text string) float64 {
	if text == "" {
		return 0
	}
	q, err := resource.ParseQuantity(text)
	if err != nil {
		return 0
	}
	return float64(q.Value())
}

func (v connection) pvcView(ctx context.Context, proxy string) (any, error) {
	exprs := []namedExpr{
		panelExpr("volCap", `max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_capacity_bytes)`),
		panelExpr("volUsed", `max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_used_bytes)`),
		panelExpr("volAvail", `max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_available_bytes)`),
		panelExpr("volInodes", `max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_inodes)`),
		panelExpr("volInodesUsed", `max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_inodes_used)`),
		panelExpr("pvcInfo", `max by(namespace,persistentvolumeclaim,storageclass,volumename)(kube_persistentvolumeclaim_info)`),
		panelExpr("pvcPhase", `max by(namespace,persistentvolumeclaim,phase)(kube_persistentvolumeclaim_status_phase)`),
		panelExpr("pvcRequested", `max by(namespace,persistentvolumeclaim)(kube_persistentvolumeclaim_resource_requests_storage_bytes)`),
		panelExpr("pvcPod", `max by(namespace,persistentvolumeclaim,pod,node)(kube_pod_spec_volumes_persistentvolumeclaims_info * on(namespace,pod) group_left(node) kube_pod_info)`),
	}
	panels, warnings := v.runPanels(ctx, proxy, exprs)
	type pvcItem struct {
		Namespace, Name, StorageClass, VolumeName, Phase         string
		RequestedBytes, CapacityBytes, UsedBytes, AvailableBytes *float64
		InodeTotal, InodeUsed, InodePct                          *float64
		Pods, Nodes                                              []string
		StatsAvailable                                           bool
	}
	rows := map[string]*pvcItem{}
	ensure := func(ns, name string) *pvcItem {
		key := ns + "/" + name
		if item, ok := rows[key]; ok {
			return item
		}
		item := &pvcItem{Namespace: ns, Name: name, Pods: []string{}, Nodes: []string{}}
		rows[key] = item
		return item
	}
	for _, p := range panels["pvcInfo"] {
		ns, name := p.Metric["namespace"], p.Metric["persistentvolumeclaim"]
		if ns == "" || name == "" {
			continue
		}
		item := ensure(ns, name)
		item.StorageClass = p.Metric["storageclass"]
		item.VolumeName = p.Metric["volumename"]
	}
	for _, p := range panels["pvcPhase"] {
		if p.Value < 1 {
			continue
		}
		ns, name := p.Metric["namespace"], p.Metric["persistentvolumeclaim"]
		if ns == "" || name == "" {
			continue
		}
		ensure(ns, name).Phase = p.Metric["phase"]
	}
	for _, p := range panels["pvcRequested"] {
		ns, name := p.Metric["namespace"], p.Metric["persistentvolumeclaim"]
		if ns == "" || name == "" {
			continue
		}
		ensure(ns, name).RequestedBytes = fptr(p.Value)
	}
	for _, p := range panels["volCap"] {
		ns, name := p.Metric["namespace"], p.Metric["persistentvolumeclaim"]
		if ns == "" || name == "" {
			continue
		}
		ensure(ns, name).CapacityBytes = fptr(p.Value)
	}
	for _, p := range panels["volUsed"] {
		ns, name := p.Metric["namespace"], p.Metric["persistentvolumeclaim"]
		if ns == "" || name == "" {
			continue
		}
		ensure(ns, name).UsedBytes = fptr(p.Value)
	}
	for _, p := range panels["volAvail"] {
		ns, name := p.Metric["namespace"], p.Metric["persistentvolumeclaim"]
		if ns == "" || name == "" {
			continue
		}
		ensure(ns, name).AvailableBytes = fptr(p.Value)
	}
	for _, p := range panels["volInodes"] {
		ns, name := p.Metric["namespace"], p.Metric["persistentvolumeclaim"]
		if ns == "" || name == "" {
			continue
		}
		ensure(ns, name).InodeTotal = fptr(p.Value)
	}
	for _, p := range panels["volInodesUsed"] {
		ns, name := p.Metric["namespace"], p.Metric["persistentvolumeclaim"]
		if ns == "" || name == "" {
			continue
		}
		ensure(ns, name).InodeUsed = fptr(p.Value)
	}
	for _, p := range panels["pvcPod"] {
		ns, name := p.Metric["namespace"], p.Metric["persistentvolumeclaim"]
		if ns == "" || name == "" {
			continue
		}
		item := ensure(ns, name)
		if pod := p.Metric["pod"]; pod != "" {
			item.Pods = appendUnique(item.Pods, pod)
		}
		if node := p.Metric["node"]; node != "" {
			item.Nodes = appendUnique(item.Nodes, node)
		}
	}
	// 合并 Kubernetes API 中的 PVC/PV/StorageClass 元数据，确保未挂载或暂无统计的 PVC 也会出现。
	apiErr := ""
	if raw, err := v.request(ctx, "/api/v1/persistentvolumeclaims", ""); err != nil {
		apiErr = err.Error()
		warnings = append(warnings, "PVC 列表读取失败："+err.Error())
	} else {
		var list struct {
			Items []struct {
				Metadata struct {
					Name, Namespace, CreationTimestamp string
				}
				Spec struct {
					StorageClassName string
					VolumeName       string
					AccessModes      []string
					Resources        struct {
						Requests map[string]string
					}
				}
				Status struct {
					Phase    string
					Capacity map[string]string
				}
			}
		}
		if json.Unmarshal(raw, &list) == nil {
			for _, p := range list.Items {
				item := ensure(p.Metadata.Namespace, p.Metadata.Name)
				if item.StorageClass == "" {
					item.StorageClass = p.Spec.StorageClassName
				}
				if item.VolumeName == "" {
					item.VolumeName = p.Spec.VolumeName
				}
				if item.Phase == "" {
					item.Phase = p.Status.Phase
				}
				if item.RequestedBytes == nil {
					if q := parseQuantityBytes(p.Spec.Resources.Requests["storage"]); q > 0 {
						item.RequestedBytes = fptr(q)
					}
				}
				if item.CapacityBytes == nil {
					if q := parseQuantityBytes(p.Status.Capacity["storage"]); q > 0 {
						item.CapacityBytes = fptr(q)
					}
				}
			}
		}
	}
	out := make([]object, 0, len(rows))
	var totalCap, totalUsed float64
	withStats, bound := 0, 0
	for _, item := range rows {
		row := object{
			"namespace": item.Namespace, "name": item.Name,
			"storageClass": item.StorageClass, "volumeName": item.VolumeName, "phase": item.Phase,
			"requestedBytes": item.RequestedBytes, "capacityBytes": item.CapacityBytes,
			"usedBytes": item.UsedBytes, "availableBytes": item.AvailableBytes,
			"inodeTotal": item.InodeTotal, "inodeUsed": item.InodeUsed, "inodePct": nil,
			"pods": item.Pods, "nodes": item.Nodes,
			"usedPct": nil, "statsAvailable": false, "reason": "",
		}
		if item.Phase == "Bound" {
			bound++
		}
		if item.UsedBytes != nil && item.CapacityBytes != nil && *item.CapacityBytes > 0 {
			used := *item.UsedBytes
			capacity := *item.CapacityBytes
			row["statsAvailable"] = true
			row["usedPct"] = used / capacity * 100
			if item.AvailableBytes == nil {
				row["availableBytes"] = fptr(capacity - used)
			}
			withStats++
			totalCap += capacity
			totalUsed += used
		} else {
			reason := "kubelet 未返回该卷统计：CSI 驱动不支持容量统计、卷尚未挂载或采集权限不足"
			if item.Phase != "" && item.Phase != "Bound" {
				reason = "PVC 当前状态为 " + item.Phase + "，尚未绑定到存储卷"
			} else if len(item.Pods) == 0 {
				reason = "未被任何 Pod 挂载，kubelet 暂无卷容量统计"
			}
			row["reason"] = reason
		}
		if item.InodeTotal != nil && item.InodeUsed != nil && *item.InodeTotal > 0 {
			row["inodePct"] = *item.InodeUsed / *item.InodeTotal * 100
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		pi, pj := out[i]["usedPct"], out[j]["usedPct"]
		if pi == nil && pj == nil {
			return fmt.Sprint(out[i]["namespace"], out[i]["name"]) < fmt.Sprint(out[j]["namespace"], out[j]["name"])
		}
		if pi == nil {
			return false
		}
		if pj == nil {
			return true
		}
		return pi.(float64) > pj.(float64)
	})
	var usagePct *float64
	if totalCap > 0 {
		usagePct = fptr(totalUsed / totalCap * 100)
	}
	namespaces := []string{}
	for _, item := range rows {
		namespaces = appendUnique(namespaces, item.Namespace)
	}
	sort.Strings(namespaces)
	apiReason := ""
	if apiErr != "" {
		apiReason = apiErr
	}
	return object{
		"pvcs": out,
		"summary": object{
			"total": len(out), "bound": bound, "withStats": withStats,
			"capacityBytes": totalCap, "usedBytes": totalUsed, "usagePct": usagePct,
			"hasStats": withStats > 0,
		},
		"namespaces": namespaces,
		"warnings":   warnings,
		"apiError":   apiReason,
	}, nil
}
