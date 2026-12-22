package k8s

import (
	"context"
	"encoding/json"
	"net"
	"sort"
	"strconv"
	"strings"
)

const (
	topologyMaxWorkloads = 32
	topologyMaxEdges     = 160
)

type topologyOwner struct {
	kind string
	name string
}

type topologyWorkload struct {
	id          string
	namespace   string
	name        string
	kind        string
	pods        int
	rxBps       float64
	txBps       float64
	nodeTraffic map[string]float64
	nodeNames   map[string]bool
}

type topologyNodeStat struct {
	rxBps float64
	txBps float64
	pods  int
}

type topologyNamespaceStat struct {
	workloads map[string]bool
	pods      int
	rxBps     float64
	txBps     float64
}

type topologyEntity struct {
	ns       string
	name     string
	external bool
}

func (e topologyEntity) key() string {
	if e.ns == "" {
		return e.name
	}
	return e.ns + "/" + e.name
}

type topologyEdgeAccum struct {
	source    topologyEntity
	target    topologyEntity
	value     float64
	errors    float64
	bytes     float64
	unit      string
	kind      string
	protocols map[string]bool
}

type topologyNode struct {
	id          string
	namespace   string
	name        string
	kind        string
	role        string
	external    bool
	pods        int
	rxBps       float64
	txBps       float64
	flowValue   float64
	flowUnit    string
	nodeList    []string
	flowIn      float64
	flowOut     float64
	edgeCount   int
	nodeStatRef *topologyNodeStat
}

func (v connection) topologyView(ctx context.Context, proxy string) (any, error) {
	exprs := []namedExpr{
		panelExpr("podInfo", `max by(namespace,pod,node,pod_ip,created_by_kind,created_by_name)(kube_pod_info)`),
		panelExpr("podOwner", `max by(namespace,pod,owner_kind,owner_name)(kube_pod_owner{owner_is_controller="true"})`),
		panelExpr("rsOwner", `max by(namespace,replicaset,owner_kind,owner_name)(kube_replicaset_owner{owner_is_controller="true"})`),
		panelExpr("nodes", `max by(node)(kube_node_info)`),
		panelExpr("podRx", `sum by(namespace,pod)(rate(container_network_receive_bytes_total{job="cadvisor",namespace!="",pod!="",interface!~"lo"}[2m]))`),
		panelExpr("podTx", `sum by(namespace,pod)(rate(container_network_transmit_bytes_total{job="cadvisor",namespace!="",pod!="",interface!~"lo"}[2m]))`),
		panelExpr("istioReqSource", `sum by(source_workload_namespace,source_workload,destination_workload_namespace,destination_workload,destination_service_name,destination_service_namespace,response_code,request_protocol)(rate(istio_requests_total{reporter="source"}[2m]))`),
		panelExpr("istioReqDest", `sum by(source_workload_namespace,source_workload,destination_workload_namespace,destination_workload,destination_service_name,destination_service_namespace,response_code,request_protocol)(rate(istio_requests_total{reporter="destination"}[2m]))`),
		panelExpr("istioTcp", `sum by(source_workload_namespace,source_workload,destination_workload_namespace,destination_workload,destination_service_name,destination_service_namespace)(rate(istio_tcp_sent_bytes_total{reporter="source"}[2m]))`),
		panelExpr("hubbleFlows", `sum by(source,destination,source_namespace,source_workload,source_pod,destination_namespace,destination_workload,destination_pod,protocol,verdict)(rate(hubble_flows_processed_total[2m]))`),
		panelExpr("hubbleHttp", `sum by(source,destination,source_namespace,source_workload,source_pod,destination_namespace,destination_workload,destination_pod,method,status)(rate(hubble_http_requests_total[2m]))`),
	}
	panels, warnings := v.runPanels(ctx, proxy, exprs)

	podNodes := map[string]string{}
	owners, rsOwners := podControllerOwners(panels)
	podInfo := map[string]map[string]string{}
	for _, p := range panels["podInfo"] {
		ns, pod := p.Metric["namespace"], p.Metric["pod"]
		if ns == "" || pod == "" {
			continue
		}
		key := ns + "/" + pod
		podInfo[key] = p.Metric
		if p.Metric["node"] != "" {
			podNodes[key] = p.Metric["node"]
		}
		if _, exists := owners[key]; !exists && p.Metric["created_by_name"] != "" {
			owner := topologyOwner{kind: p.Metric["created_by_kind"], name: p.Metric["created_by_name"]}
			if owner.kind == "ReplicaSet" {
				if parent, ok := rsOwners[ns+"/"+owner.name]; ok && parent.name != "" {
					owner = parent
				}
			}
			if owner.kind == "" {
				owner.kind = "Workload"
			}
			owners[key] = owner
		}
	}

	podTraffic := map[string][2]float64{}
	podSet := map[string]bool{}
	for key := range podInfo {
		podSet[key] = true
	}
	for key := range owners {
		podSet[key] = true
	}
	for _, p := range panels["podRx"] {
		ns, pod := p.Metric["namespace"], p.Metric["pod"]
		if ns == "" || pod == "" {
			continue
		}
		key := ns + "/" + pod
		podSet[key] = true
		traffic := podTraffic[key]
		traffic[0] = p.Value
		podTraffic[key] = traffic
	}
	for _, p := range panels["podTx"] {
		ns, pod := p.Metric["namespace"], p.Metric["pod"]
		if ns == "" || pod == "" {
			continue
		}
		key := ns + "/" + pod
		podSet[key] = true
		traffic := podTraffic[key]
		traffic[1] = p.Value
		podTraffic[key] = traffic
	}

	workloads := map[string]*topologyWorkload{}
	nodeStats := map[string]*topologyNodeStat{}
	nsStats := map[string]*topologyNamespaceStat{}
	k8sNodeSet := map[string]bool{}
	for _, p := range panels["nodes"] {
		if node := p.Metric["node"]; node != "" {
			k8sNodeSet[node] = true
		}
	}
	totalPods := 0
	for key := range podSet {
		parts := strings.SplitN(key, "/", 2)
		if len(parts) != 2 {
			continue
		}
		ns, pod := parts[0], parts[1]
		owner, ok := owners[key]
		if !ok || owner.name == "" {
			owner = topologyOwner{kind: "Pod", name: pod}
		}
		wlKey := ns + "/" + owner.name
		wl, ok := workloads[wlKey]
		if !ok {
			wl = &topologyWorkload{
				id: "wl:" + wlKey, namespace: ns, name: owner.name, kind: owner.kind,
				nodeTraffic: map[string]float64{}, nodeNames: map[string]bool{},
			}
			workloads[wlKey] = wl
		}
		nsStat, ok := nsStats[ns]
		if !ok {
			nsStat = &topologyNamespaceStat{workloads: map[string]bool{}}
			nsStats[ns] = nsStat
		}
		traffic := podTraffic[key]
		wl.pods++
		wl.rxBps += traffic[0]
		wl.txBps += traffic[1]
		nsStat.pods++
		nsStat.workloads[wlKey] = true
		nsStat.rxBps += traffic[0]
		nsStat.txBps += traffic[1]

		node := podNodes[key]
		totalPods++
		if node == "" {
			continue
		}
		k8sNodeSet[node] = true
		wl.nodeNames[node] = true
		wl.nodeTraffic[node] += traffic[0] + traffic[1]
		stat, ok := nodeStats[node]
		if !ok {
			stat = &topologyNodeStat{}
			nodeStats[node] = stat
		}
		stat.rxBps += traffic[0]
		stat.txBps += traffic[1]
		stat.pods++
	}

	totalRx, totalTx := 0.0, 0.0
	for _, ns := range nsStats {
		totalRx += ns.rxBps
		totalTx += ns.txBps
	}
	nsList := make([]object, 0, len(nsStats))
	for name, stat := range nsStats {
		nsList = append(nsList, object{
			"name": name, "workloads": len(stat.workloads), "pods": stat.pods,
			"rxBps": stat.rxBps, "txBps": stat.txBps, "totalBps": stat.rxBps + stat.txBps,
		})
	}
	sort.Slice(nsList, func(i, j int) bool {
		vi, _ := nsList[i]["totalBps"].(float64)
		vj, _ := nsList[j]["totalBps"].(float64)
		if vi == vj {
			return str(nsList[i]["name"]) < str(nsList[j]["name"])
		}
		return vi > vj
	})

	workloadList := make([]*topologyWorkload, 0, len(workloads))
	for _, wl := range workloads {
		workloadList = append(workloadList, wl)
	}
	sort.Slice(workloadList, func(i, j int) bool {
		bi, bj := workloadList[i].rxBps+workloadList[i].txBps, workloadList[j].rxBps+workloadList[j].txBps
		if bi == bj {
			if workloadList[i].pods == workloadList[j].pods {
				return workloadList[i].id < workloadList[j].id
			}
			return workloadList[i].pods > workloadList[j].pods
		}
		return bi > bj
	})

	flowEdges, flowSource, flowLabel, flowKind, flowUnit := topologyFlowEdges(panels)
	mode := "basic"
	truncated := false
	truncatedWorkloads := 0
	notice := "未检测到 Istio / Cilium Hubble 调用级指标；当前展示工作负载流量与节点分布。接入服务网格、Hubble 或独立 eBPF 采集器（Pixie / OBI）后会自动切换为服务调用拓扑。"
	nodes := []object{}
	edges := []object{}

	if len(flowEdges) > 0 {
		mode = "flow"
		notice = ""
		nodes, edges, truncated = topologyFlowGraph(flowEdges, workloads, flowUnit)
		if truncated {
			notice = "当前仅展示速率最高的 " + strconv.Itoa(topologyMaxEdges) + " 条调用关系，可通过命名空间筛选缩小范围。"
		}
	} else {
		nodes, edges, truncatedWorkloads, truncated = topologyBasicGraph(workloadList, nsStats, nodeStats, k8sNodeSet)
		if hint := v.ciliumTopologyNotice(ctx); hint != "" {
			notice = hint
		}
		if truncatedWorkloads > 0 {
			notice += " 仅展示流量前 " + strconv.Itoa(topologyMaxWorkloads) + " 个工作负载（共 " + strconv.Itoa(len(workloadList)) + " 个）。"
		}
	}

	flowTotal := 0.0
	if mode == "flow" {
		for _, e := range flowEdges {
			flowTotal += e.value
		}
	}
	summary := object{
		"mode": mode, "namespaces": len(nsStats), "workloads": len(workloads), "pods": totalPods,
		"nodes": len(k8sNodeSet), "entities": len(nodes), "edges": len(edges),
		"rxBps": totalRx, "txBps": totalTx, "flowTotal": flowTotal, "flowUnit": flowUnit,
	}
	result := object{
		"mode": mode, "flowSource": flowSource, "flowLabel": flowLabel, "flowKind": flowKind,
		"flowUnit": flowUnit, "notice": notice, "summary": summary,
		"nodes": nodes, "edges": edges, "namespaces": nsList,
		"truncated": truncated, "truncatedWorkloads": truncatedWorkloads,
		"warnings": warnings,
	}
	return result, nil
}

func (v connection) ciliumTopologyNotice(ctx context.Context) string {
	if v.Server == "" {
		return ""
	}
	raw, err := v.request(ctx, "/api/v1/namespaces/kube-system/configmaps/cilium-config", "")
	if err != nil {
		return ""
	}
	var cm struct {
		Data map[string]string
	}
	if json.Unmarshal(raw, &cm) != nil {
		return ""
	}
	enable := strings.EqualFold(strings.TrimSpace(cm.Data["enable-hubble"]), "true")
	metrics := strings.TrimSpace(cm.Data["hubble-metrics"])
	if !enable && metrics == "" {
		return "检测到 Cilium，但 cilium-config 未启用 Hubble 指标（enable-hubble=true 且配置 hubble-metrics）；当前展示基础视图。启用并配置 source/destination 上下文后可生成服务调用拓扑。"
	}
	lower := strings.ToLower(metrics)
	hasContext := strings.Contains(lower, "sourcecontext") ||
		strings.Contains(lower, "destinationcontext") ||
		strings.Contains(lower, "labelscontext") ||
		(strings.Contains(lower, "source_workload") && strings.Contains(lower, "destination_workload")) ||
		(strings.Contains(lower, "source_namespace") && strings.Contains(lower, "destination_namespace"))
	if !hasContext {
		return "检测到 Cilium Hubble 指标，但 hubble-metrics 未发现 source/destination 上下文配置；当前展示基础视图。请为 flow / httpV2 配置 sourceContext/destinationContext 或 labelsContext（source_workload、destination_workload 等）。"
	}
	if !enable {
		return "检测到 Cilium Hubble 配置，但 cilium-config 中 enable-hubble 未开启为 true；当前展示基础视图。请确认 Hubble 与 metrics 端点已启用。"
	}
	return "检测到 Cilium Hubble 指标配置，但 VictoriaMetrics 中暂无 Hubble 调用数据；当前展示基础视图。请在「套件管理 → 升级 / 修复套件」更新抓取配置，并确认 kube-system/hubble-metrics 服务及其 9965 指标端口可访问。"
}

func topologyFlowEdges(panels map[string][]vmPoint) (edges map[string]*topologyEdgeAccum, source, label, kind, unit string) {
	reqEdges := topologyIstioEdges(panels["istioReqSource"])
	if len(reqEdges) == 0 {
		reqEdges = topologyIstioEdges(panels["istioReqDest"])
	}
	if len(reqEdges) > 0 {
		tcpEdges := topologyIstioTcpEdges(panels["istioTcp"])
		for pair, acc := range reqEdges {
			if tcp, ok := tcpEdges[pair]; ok {
				acc.bytes = tcp.value
			}
		}
		return reqEdges, "istio", "Istio 服务调用", "L7 HTTP / gRPC", "req/s"
	}
	if tcpEdges := topologyIstioTcpEdges(panels["istioTcp"]); len(tcpEdges) > 0 {
		return tcpEdges, "istio", "Istio TCP 调用", "L4 TCP", "B/s"
	}
	if flows := topologyHubbleEdges(panels["hubbleFlows"], false); len(flows) > 0 {
		return flows, "hubble", "Cilium Hubble 流量", "L3 / L4 流量", "flows/s"
	}
	if http := topologyHubbleEdges(panels["hubbleHttp"], true); len(http) > 0 {
		return http, "hubble", "Cilium Hubble HTTP 调用", "L7 HTTP", "req/s"
	}
	return map[string]*topologyEdgeAccum{}, "", "", "", ""
}

func topologyIstioEdges(rows []vmPoint) map[string]*topologyEdgeAccum {
	edges := map[string]*topologyEdgeAccum{}
	for _, p := range rows {
		src := topologyNormalizeEntity(p.Metric["source_workload_namespace"], p.Metric["source_workload"])
		dstNS := p.Metric["destination_workload_namespace"]
		dstName := p.Metric["destination_workload"]
		if dstName == "" {
			dstName = p.Metric["destination_service_name"]
			dstNS = p.Metric["destination_service_namespace"]
		}
		dst := topologyNormalizeEntity(dstNS, dstName)
		if src.name == "" || dst.name == "" {
			continue
		}
		errs := 0.0
		if code := strings.TrimSpace(p.Metric["response_code"]); code != "" && code != "0" {
			if n, err := strconv.Atoi(code); err == nil && n >= 500 {
				errs = p.Value
			}
		}
		topologyAccumulateEdge(edges, src, dst, p.Value, errs, "req/s", "HTTP", p.Metric["request_protocol"])
	}
	return edges
}

func topologyIstioTcpEdges(rows []vmPoint) map[string]*topologyEdgeAccum {
	edges := map[string]*topologyEdgeAccum{}
	for _, p := range rows {
		src := topologyNormalizeEntity(p.Metric["source_workload_namespace"], p.Metric["source_workload"])
		dstNS := p.Metric["destination_workload_namespace"]
		dstName := p.Metric["destination_workload"]
		if dstName == "" {
			dstName = p.Metric["destination_service_name"]
			dstNS = p.Metric["destination_service_namespace"]
		}
		dst := topologyNormalizeEntity(dstNS, dstName)
		if src.name == "" || dst.name == "" {
			continue
		}
		topologyAccumulateEdge(edges, src, dst, p.Value, 0, "B/s", "TCP", "")
	}
	return edges
}

func topologyHubbleEdges(rows []vmPoint, http bool) map[string]*topologyEdgeAccum {
	edges := map[string]*topologyEdgeAccum{}
	for _, p := range rows {
		src := topologyHubbleEntity(p.Metric, "source")
		dst := topologyHubbleEntity(p.Metric, "destination")
		if src.name == "" || dst.name == "" {
			continue
		}
		errs := 0.0
		if http {
			if status := strings.TrimSpace(p.Metric["status"]); status != "" {
				if n, err := strconv.Atoi(status); err == nil && n >= 500 {
					errs = p.Value
				}
			}
			topologyAccumulateEdge(edges, src, dst, p.Value, errs, "req/s", "HTTP", p.Metric["method"])
		} else {
			if strings.EqualFold(strings.TrimSpace(p.Metric["verdict"]), "DROPPED") {
				errs = p.Value
			}
			topologyAccumulateEdge(edges, src, dst, p.Value, errs, "flows/s", "L3/L4", p.Metric["protocol"])
		}
	}
	return edges
}

func topologyNormalizeEntity(namespace, name string) topologyEntity {
	ns := strings.TrimSpace(namespace)
	name = strings.TrimSpace(name)
	if name == "" {
		return topologyEntity{}
	}
	if ns == "" && strings.Contains(name, "/") {
		parts := strings.SplitN(name, "/", 2)
		ns, name = parts[0], parts[1]
	}
	if ns != "" {
		name = strings.TrimPrefix(name, ns+"/")
	}
	if strings.HasPrefix(name, "reserved:") {
		label := strings.TrimPrefix(name, "reserved:")
		if label == "world" {
			return topologyEntity{name: "外部网络", external: true}
		}
		return topologyEntity{name: label}
	}
	if net.ParseIP(name) != nil {
		return topologyEntity{name: name, external: true}
	}
	return topologyEntity{ns: ns, name: name}
}

func topologyHubbleEntity(metric map[string]string, side string) topologyEntity {
	ns := metric[side+"_namespace"]
	name := metric[side+"_workload"]
	if name == "" {
		name = metric[side+"_app"]
	}
	if name == "" {
		name = metric[side]
	}
	if name == "" {
		name = metric[side+"_pod"]
	}
	entity := topologyNormalizeEntity(ns, name)
	if entity.ns == "" && ns == "" && metric[side] != "" && metric[side] != name {
		if alt := topologyNormalizeEntity("", metric[side]); alt.ns != "" && alt.name == entity.name {
			entity.ns = alt.ns
		}
	}
	return entity
}

func topologyAccumulateEdge(edges map[string]*topologyEdgeAccum, src, dst topologyEntity, value, errs float64, unit, kind, protocol string) {
	if value <= 0 || src.key() == dst.key() {
		return
	}
	key := src.key() + "\x00" + dst.key()
	acc, ok := edges[key]
	if !ok {
		acc = &topologyEdgeAccum{source: src, target: dst, unit: unit, kind: kind, protocols: map[string]bool{}}
		edges[key] = acc
	}
	acc.value += value
	acc.errors += errs
	if protocol = strings.TrimSpace(protocol); protocol != "" {
		acc.protocols[protocol] = true
	}
}

func topologyBasicGraph(workloadList []*topologyWorkload, nsStats map[string]*topologyNamespaceStat, nodeStats map[string]*topologyNodeStat, k8sNodes map[string]bool) (nodes, edges []object, truncatedWorkloads int, truncated bool) {
	included := workloadList
	if len(included) > topologyMaxWorkloads {
		truncatedWorkloads = len(included) - topologyMaxWorkloads
		included = included[:topologyMaxWorkloads]
	}
	nodes = make([]object, 0, len(included)+len(k8sNodes))
	edges = make([]object, 0)
	for _, wl := range included {
		nodes = append(nodes, object{
			"id": wl.id, "namespace": wl.namespace, "name": wl.name, "kind": wl.kind, "role": "workload",
			"pods": wl.pods, "rxBps": wl.rxBps, "txBps": wl.txBps, "trafficBps": wl.rxBps + wl.txBps,
			"nodeList": sortedKeys(wl.nodeNames),
		})
		names := make([]string, 0, len(wl.nodeTraffic))
		for node := range wl.nodeTraffic {
			names = append(names, node)
		}
		sort.Strings(names)
		for _, node := range names {
			edges = append(edges, object{
				"source": wl.id, "target": "k8s:" + node, "value": wl.nodeTraffic[node],
				"unit": "B/s", "kind": "placement",
			})
		}
	}
	nodeNames := sortedBoolKeys(k8sNodes)
	for _, name := range nodeNames {
		stat := nodeStats[name]
		if stat == nil {
			stat = &topologyNodeStat{}
		}
		nodes = append(nodes, object{
			"id": "k8s:" + name, "namespace": "", "name": name, "kind": "Node", "role": "node",
			"pods": stat.pods, "rxBps": stat.rxBps, "txBps": stat.txBps, "trafficBps": stat.rxBps + stat.txBps,
		})
	}
	sort.SliceStable(edges, func(i, j int) bool {
		vi, _ := edges[i]["value"].(float64)
		vj, _ := edges[j]["value"].(float64)
		return vi > vj
	})
	if len(edges) > topologyMaxEdges {
		edges = edges[:topologyMaxEdges]
		truncated = true
	}
	return nodes, edges, truncatedWorkloads, truncated
}

func topologyFlowGraph(flowEdges map[string]*topologyEdgeAccum, workloads map[string]*topologyWorkload, flowUnit string) (nodes, edges []object, truncated bool) {
	nodeMap := map[string]*topologyNode{}
	ensureNode := func(entity topologyEntity) *topologyNode {
		key := entity.key()
		if wl, ok := workloads[key]; ok {
			if node, ok := nodeMap[wl.id]; ok {
				return node
			}
			node := &topologyNode{
				id: wl.id, namespace: wl.namespace, name: wl.name, kind: wl.kind, role: "workload",
				pods: wl.pods, rxBps: wl.rxBps, txBps: wl.txBps, flowUnit: flowUnit,
				nodeList: sortedKeys(wl.nodeNames),
			}
			nodeMap[wl.id] = node
			return node
		}
		id := "flow:" + key
		if node, ok := nodeMap[id]; ok {
			return node
		}
		role, kind := "service", "Service"
		if entity.external {
			role, kind = "external", "External"
		} else if entity.ns == "" {
			role, kind = "service", "Service"
		}
		node := &topologyNode{
			id: id, namespace: entity.ns, name: entity.name, kind: kind, role: role,
			external: entity.external, flowUnit: flowUnit,
		}
		nodeMap[id] = node
		return node
	}

	list := make([]*topologyEdgeAccum, 0, len(flowEdges))
	for _, acc := range flowEdges {
		list = append(list, acc)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].value == list[j].value {
			return list[i].source.key()+list[i].target.key() < list[j].source.key()+list[j].target.key()
		}
		return list[i].value > list[j].value
	})
	if len(list) > topologyMaxEdges {
		list = list[:topologyMaxEdges]
		truncated = true
	}
	edges = make([]object, 0, len(list))
	for _, acc := range list {
		src := ensureNode(acc.source)
		dst := ensureNode(acc.target)
		if src == dst {
			continue
		}
		src.flowValue += acc.value
		dst.flowValue += acc.value
		src.flowOut += acc.value
		dst.flowIn += acc.value
		src.edgeCount++
		dst.edgeCount++
		protocols := make([]string, 0, len(acc.protocols))
		for proto := range acc.protocols {
			protocols = append(protocols, proto)
		}
		sort.Strings(protocols)
		if len(protocols) > 4 {
			protocols = protocols[:4]
		}
		edge := object{
			"source": src.id, "target": dst.id, "value": acc.value, "unit": acc.unit,
			"kind": acc.kind, "errors": acc.errors,
		}
		if acc.bytes > 0 {
			edge["bytes"] = acc.bytes
		}
		if len(protocols) > 0 {
			edge["protocol"] = strings.Join(protocols, " / ")
		}
		edges = append(edges, edge)
	}
	nodeList := make([]*topologyNode, 0, len(nodeMap))
	for _, node := range nodeMap {
		nodeList = append(nodeList, node)
	}
	sort.Slice(nodeList, func(i, j int) bool {
		if nodeList[i].flowValue == nodeList[j].flowValue {
			return nodeList[i].id < nodeList[j].id
		}
		return nodeList[i].flowValue > nodeList[j].flowValue
	})
	nodes = make([]object, 0, len(nodeList))
	for _, node := range nodeList {
		nodes = append(nodes, object{
			"id": node.id, "namespace": node.namespace, "name": node.name, "kind": node.kind, "role": node.role,
			"external": node.external, "pods": node.pods, "rxBps": node.rxBps, "txBps": node.txBps,
			"trafficBps": node.rxBps + node.txBps, "flowValue": node.flowValue, "flowIn": node.flowIn,
			"flowOut": node.flowOut, "flowUnit": node.flowUnit, "edgeCount": node.edgeCount,
			"nodeList": node.nodeList,
		})
	}
	return nodes, edges, truncated
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func sortedBoolKeys(set map[string]bool) []string {
	return sortedKeys(set)
}

func podControllerOwners(panels map[string][]vmPoint) (map[string]topologyOwner, map[string]topologyOwner) {
	owners := map[string]topologyOwner{}
	rsOwners := map[string]topologyOwner{}

	for _, p := range panels["rsOwner"] {
		ns, rs := p.Metric["namespace"], p.Metric["replicaset"]
		if ns == "" || rs == "" || p.Metric["owner_name"] == "" {
			continue
		}
		rsOwners[ns+"/"+rs] = topologyOwner{kind: p.Metric["owner_kind"], name: p.Metric["owner_name"]}
	}
	for _, p := range panels["podOwner"] {
		ns, pod := p.Metric["namespace"], p.Metric["pod"]
		if ns == "" || pod == "" || p.Metric["owner_name"] == "" {
			continue
		}
		owner := topologyOwner{kind: p.Metric["owner_kind"], name: p.Metric["owner_name"]}
		if owner.kind == "ReplicaSet" {
			if parent, ok := rsOwners[ns+"/"+owner.name]; ok && parent.name != "" {
				owner = parent
			}
		}
		owners[ns+"/"+pod] = owner
	}
	return owners, rsOwners
}
