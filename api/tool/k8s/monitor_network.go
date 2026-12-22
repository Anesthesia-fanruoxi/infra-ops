package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type configMapReader func(ctx context.Context, namespace, name string) (map[string]string, error)

var kernelVersionPattern = regexp.MustCompile(`^(\d+)\.(\d+)`)

// monitorNetworkReport inspects CNI, eBPF/Hubble, service mesh and kernel versions.
// It is advisory for the future traffic-topology page and never blocks suite installation.
func monitorNetworkReport(ctx context.Context, readConfig configMapReader, nodesRaw, podsRaw, dsRaw []byte, podErr, dsErr string) object {
	warnings := []string{}
	result := object{
		"cni":               "未识别",
		"cniID":             "",
		"cniSource":         "",
		"cniMode":           "未知",
		"ebpf":              object{"enabled": nil, "source": "", "detail": "尚未识别到网络插件"},
		"hubble":            object{"applicable": false, "enabled": false, "metrics": false, "detail": "未检测到 Cilium，Hubble 不适用"},
		"serviceMesh":       []string{},
		"serviceMeshDetail": "",
		"kernel":            monitorKernelFacts(nodesRaw),
		"mode":              "unknown",
		"level":             "unknown",
		"topologyLabel":     "未识别网络插件",
		"topologyDetail":    "未识别到主流网络插件，无法判断 eBPF 数据面；请核对集群 CNI 类型",
		"warnings":          warnings,
	}
	if podErr != "" {
		warnings = append(warnings, "Pod 列表读取失败，服务网格与网络插件兜底识别不完整："+podErr)
	}
	if dsErr != "" {
		warnings = append(warnings, "DaemonSet 列表读取失败，网络插件识别已降级："+dsErr)
	}

	candidate, _ := detectCNIPlugin(dsRaw, podsRaw)
	mesh, meshDetail := detectServiceMesh(podsRaw)
	result["serviceMesh"] = mesh
	result["serviceMeshDetail"] = meshDetail

	ebpf := object{"enabled": nil, "source": "", "detail": "尚未识别到网络插件"}
	hubble := object{"applicable": false, "enabled": false, "metrics": false, "detail": "未检测到 Cilium，Hubble 不适用"}
	if candidate != nil {
		result["cni"] = candidate.Name
		result["cniID"] = candidate.ID
		result["cniSource"] = candidate.Source
		hubble = object{"applicable": false, "enabled": false, "metrics": false, "detail": "当前网络插件为 " + candidate.Name + "，Hubble 仅适用于 Cilium"}
		switch candidate.ID {
		case "cilium":
			result["cniMode"] = "eBPF"
			ebpf = object{"enabled": true, "source": "Cilium 数据面", "detail": "Cilium 使用 eBPF 作为数据面"}
			var warn string
			hubble, warn = inspectCiliumHubble(ctx, readConfig, candidate.Namespace)
			if warn != "" {
				warnings = append(warnings, warn)
			}
		case "calico":
			var warn string
			bpf, source, warn := inspectCalicoEBPF(ctx, readConfig, candidate)
			if warn != "" {
				warnings = append(warnings, warn)
			}
			if bpf {
				result["cniMode"] = "eBPF"
				ebpf = object{"enabled": true, "source": source, "detail": "Calico eBPF 数据面已启用（" + source + "）"}
			} else {
				result["cniMode"] = "iptables / IPVS"
				ebpf = object{"enabled": false, "source": "Calico 数据面", "detail": "Calico 未检测到 Felix eBPF 开关，默认使用 iptables / IPVS 数据面"}
			}
		case "flannel":
			backend := inspectFlannelBackend(ctx, readConfig, candidate.Namespace)
			if backend != "" {
				result["cniMode"] = backend
			} else {
				result["cniMode"] = "VXLAN / host-gw"
			}
			ebpf = object{"enabled": false, "source": "Flannel 数据面", "detail": "Flannel 使用 VXLAN / host-gw 数据面，不依赖 eBPF"}
		case "terway":
			mode, bpf, terway, hubbleDetail, terwayWarnings := inspectTerway(ctx, readConfig, candidate, nodesRaw, dsRaw, obj(result["kernel"]))
			warnings = append(warnings, terwayWarnings...)
			result["cniMode"] = mode
			result["terway"] = terway
			ebpf = bpf
			hubble = object{"applicable": false, "enabled": false, "metrics": false, "detail": hubbleDetail}
		case "antrea":
			result["cniMode"] = "OVS"
			ebpf = object{"enabled": false, "source": "Antrea 数据面", "detail": "Antrea 使用 OVS 数据面，未检测到 eBPF 流量观测能力"}
		case "kube-ovn":
			result["cniMode"] = "OVS / OVN"
			ebpf = object{"enabled": false, "source": "Kube-OVN 数据面", "detail": "Kube-OVN 使用 OVS / OVN 数据面，未检测到 eBPF"}
		case "canal":
			result["cniMode"] = "VXLAN"
			ebpf = object{"enabled": false, "source": "Canal 数据面", "detail": "Canal 使用 Flannel + Calico 策略数据面，未检测到 eBPF"}
		case "aws-vpc-cni":
			result["cniMode"] = "ENI / iptables"
			ebpf = object{"enabled": false, "source": "AWS VPC CNI 数据面", "detail": "AWS VPC CNI 使用 ENI / iptables 数据面，未检测到 eBPF"}
		case "azure-cni":
			result["cniMode"] = "Azure CNI"
			ebpf = object{"enabled": false, "source": "Azure CNI 数据面", "detail": "Azure CNI 数据面未检测到 eBPF 流量观测能力"}
		case "multus":
			result["cniMode"] = "Multus 多网络"
			ebpf = object{"enabled": false, "source": "Multus", "detail": "仅检测到 Multus 多网络插件，未发现 eBPF 数据面配置；主 CNI 请结合其他 DaemonSet 核对"}
		default:
			result["cniMode"] = "未知"
			ebpf = object{"enabled": false, "source": "", "detail": "网络插件 " + candidate.Name + " 未发现 eBPF 数据面配置"}
		}
	} else {
		result["cniMode"] = "未知"
		ebpf = object{"enabled": false, "source": "", "detail": "未识别到网络插件，按未检测到 eBPF 数据面处理"}
	}
	result["ebpf"] = ebpf
	result["hubble"] = hubble

	level, mode, label, detail := topologyReadiness(candidate, ebpf, hubble, mesh)
	result["level"], result["mode"], result["topologyLabel"], result["topologyDetail"] = level, mode, label, detail
	result["warnings"] = warnings
	return result
}

func monitorKernelFacts(nodesRaw []byte) object {
	out := object{"versions": []string{}, "ebpfCapable": false, "datapathV2Capable": false, "detail": "未读取到 Linux 节点内核版本"}
	var list struct{ Items []object }
	if json.Unmarshal(nodesRaw, &list) != nil {
		return out
	}
	set := map[string]bool{}
	for _, node := range list.Items {
		meta := obj(node["metadata"])
		if obj(meta["labels"])["kubernetes.io/os"] != "linux" || meta["deletionTimestamp"] != nil {
			continue
		}
		kv := strings.TrimSpace(str(obj(obj(node["status"])["nodeInfo"])["kernelVersion"]))
		if kv != "" {
			set[kv] = true
		}
	}
	versions := make([]string, 0, len(set))
	for kv := range set {
		versions = append(versions, kv)
	}
	sort.Strings(versions)
	out["versions"] = versions
	minMajor, minMinor, minText := 0, 0, ""
	for _, kv := range versions {
		m := kernelVersionPattern.FindStringSubmatch(kv)
		if len(m) != 3 {
			continue
		}
		major, minor := atoiSafe(m[1]), atoiSafe(m[2])
		if minText == "" || major < minMajor || (major == minMajor && minor < minMinor) {
			minMajor, minMinor, minText = major, minor, kv
		}
	}
	if minText == "" {
		return out
	}
	capable := minMajor > 4 || (minMajor == 4 && minMinor >= 19)
	datapathV2Capable := minMajor > 5 || (minMajor == 5 && minMinor >= 10)
	out["ebpfCapable"] = capable
	out["datapathV2Capable"] = datapathV2Capable
	out["lowest"] = minText
	switch {
	case datapathV2Capable:
		out["detail"] = "Linux 内核 " + minText + "（满足 eBPF 4.19+ 与 Terway DataPath V2 5.10+ 要求）"
	case capable:
		out["detail"] = "Linux 内核 " + minText + "（满足 eBPF 4.19+；Terway DataPath V2 要求 5.10+）"
	default:
		out["detail"] = "Linux 内核 " + minText + "（低于主流 eBPF 数据面建议的 4.19）"
	}
	return out
}

func atoiSafe(text string) int {
	n := 0
	for _, ch := range text {
		if ch < '0' || ch > '9' {
			return 0
		}
		n = n*10 + int(ch-'0')
	}
	return n
}

type cniCandidate struct {
	ID, Name, Namespace, Source string
	Containers                  []any
}

func detectCNIPlugin(dsRaw, podsRaw []byte) (*cniCandidate, []string) {
	var dsList struct{ Items []object }
	if len(dsRaw) > 0 && json.Unmarshal(dsRaw, &dsList) == nil {
		var candidates []*cniCandidate
		for _, ds := range dsList.Items {
			meta := obj(ds["metadata"])
			name, ns := str(meta["name"]), str(meta["namespace"])
			if ns == "" {
				ns = "kube-system"
			}
			podSpec := obj(obj(obj(ds["spec"])["template"])["spec"])
			containers := arr(podSpec["containers"])
			id, label := classifyCNI(name, containers, obj(meta["labels"]))
			if id == "" {
				continue
			}
			candidates = append(candidates, &cniCandidate{ID: id, Name: label, Namespace: ns, Source: "DaemonSet " + ns + "/" + name, Containers: containers})
		}
		if len(candidates) > 0 {
			sort.SliceStable(candidates, func(i, j int) bool { return cniPriority(candidates[i].ID) < cniPriority(candidates[j].ID) })
			names := []string{}
			seen := map[string]bool{}
			for _, c := range candidates {
				if !seen[c.ID] {
					seen[c.ID] = true
					names = append(names, c.Name)
				}
			}
			return candidates[0], names
		}
	}
	var podList struct{ Items []object }
	if len(podsRaw) > 0 && json.Unmarshal(podsRaw, &podList) == nil {
		var candidates []*cniCandidate
		for _, pod := range podList.Items {
			meta := obj(pod["metadata"])
			name, ns := str(meta["name"]), str(meta["namespace"])
			podSpec := obj(pod["spec"])
			containers := arr(podSpec["containers"])
			id, label := classifyCNI(name, containers, obj(meta["labels"]))
			if id == "" {
				continue
			}
			candidates = append(candidates, &cniCandidate{ID: id, Name: label, Namespace: ns, Source: "Pod " + ns + "/" + name, Containers: containers})
		}
		if len(candidates) > 0 {
			sort.SliceStable(candidates, func(i, j int) bool { return cniPriority(candidates[i].ID) < cniPriority(candidates[j].ID) })
			names := []string{}
			seen := map[string]bool{}
			for _, c := range candidates {
				if !seen[c.ID] {
					seen[c.ID] = true
					names = append(names, c.Name)
				}
			}
			return candidates[0], names
		}
	}
	return nil, nil
}

func cniPriority(id string) int {
	switch id {
	case "cilium":
		return 1
	case "calico":
		return 2
	case "flannel":
		return 3
	case "terway":
		return 4
	case "antrea":
		return 5
	case "kube-ovn":
		return 6
	case "canal":
		return 7
	case "aws-vpc-cni":
		return 8
	case "azure-cni":
		return 9
	case "multus":
		return 99
	}
	return 100
}

func classifyCNI(name string, containers []any, labels object) (string, string) {
	lowerName := strings.ToLower(name)
	images := []string{}
	for _, c := range containers {
		images = append(images, strings.ToLower(str(obj(c)["image"])))
	}
	imageText := strings.Join(images, " ")
	labelText := strings.ToLower(strings.Join([]string{
		str(labels["k8s-app"]), str(labels["app"]), str(labels["app.kubernetes.io/name"]),
	}, " "))
	has := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(imageText, p) {
				return true
			}
		}
		return false
	}
	switch {
	case lowerName == "cilium" || strings.Contains(labelText, "cilium") || has("cilium/cilium"):
		return "cilium", "Cilium"
	case lowerName == "calico-node" || strings.Contains(labelText, "calico-node") || has("calico/node"):
		return "calico", "Calico"
	case strings.HasPrefix(lowerName, "kube-flannel") || lowerName == "flannel" || strings.Contains(labelText, "flannel") || has("flannel"):
		return "flannel", "Flannel"
	case strings.HasPrefix(lowerName, "terway") || strings.Contains(labelText, "terway") || has("terway"):
		return "terway", "Terway"
	case lowerName == "antrea-agent" || strings.Contains(labelText, "antrea") || has("antrea/antrea"):
		return "antrea", "Antrea"
	case strings.HasPrefix(lowerName, "kube-ovn") || has("kube-ovn"):
		return "kube-ovn", "Kube-OVN"
	case lowerName == "canal" || strings.Contains(labelText, "canal") || has("canal"):
		return "canal", "Canal"
	case lowerName == "aws-node" || has("amazon-k8s-cni"):
		return "aws-vpc-cni", "AWS VPC CNI"
	case lowerName == "azure-cns" || strings.HasPrefix(lowerName, "azure-vnet") || has("azure-vnet"):
		return "azure-cni", "Azure CNI"
	case strings.Contains(lowerName, "multus") || has("multus"):
		return "multus", "Multus"
	}
	return "", ""
}

func inspectCiliumHubble(ctx context.Context, readConfig configMapReader, namespace string) (object, string) {
	out := object{"applicable": true, "enabled": nil, "metrics": false, "detail": "未成功读取 cilium-config，Hubble 状态未知"}
	if readConfig == nil {
		return out, ""
	}
	ns := namespace
	if ns == "" || !valid.MatchString(ns) {
		ns = "kube-system"
	}
	cm, err := readConfig(ctx, ns, "cilium-config")
	if err != nil {
		return out, "读取 " + ns + "/cilium-config 失败，Hubble 状态未知：" + err.Error()
	}
	enable := strings.ToLower(strings.TrimSpace(cm["enable-hubble"]))
	metricsVal := strings.TrimSpace(cm["hubble-metrics"])
	metricsServer := strings.TrimSpace(cm["hubble-metrics-server"])
	enabled := enable == "true" || enable == "1"
	metrics := metricsVal != "" || metricsServer != ""
	out["enabled"] = enabled
	out["metrics"] = metrics
	switch {
	case enabled && metrics:
		out["detail"] = "cilium-config 已启用 Hubble 指标（enable-hubble=true）"
	case enabled:
		out["detail"] = "cilium-config 已启用 Hubble，但未配置 hubble-metrics；需补充指标导出后用于拓扑"
	default:
		out["detail"] = "cilium-config 未启用 Hubble（enable-hubble != true）"
	}
	return out, ""
}

func inspectCalicoEBPF(ctx context.Context, readConfig configMapReader, candidate *cniCandidate) (bool, string, string) {
	for _, c := range candidate.Containers {
		container := obj(c)
		for _, e := range arr(container["env"]) {
			env := obj(e)
			if !strings.EqualFold(str(env["name"]), "FELIX_BPFENABLED") {
				continue
			}
			val := strings.ToLower(strings.TrimSpace(str(env["value"])))
			if val == "" && obj(env["valueFrom"]) != nil {
				continue
			}
			return val == "true" || val == "1", "DaemonSet " + candidate.Namespace + "/calico-node FELIX_BPFENABLED=" + val, ""
		}
		args := append(arr(container["args"]), arr(container["command"])...)
		for _, arg := range args {
			text := strings.ToLower(strings.TrimSpace(str(arg)))
			if text == "--bpf-enabled" || strings.HasPrefix(text, "--bpf-enabled=true") {
				return true, "DaemonSet " + candidate.Namespace + "/calico-node 参数 --bpf-enabled", ""
			}
		}
	}
	if readConfig != nil {
		ns := candidate.Namespace
		if ns == "" || !valid.MatchString(ns) {
			ns = "kube-system"
		}
		cm, err := readConfig(ctx, ns, "calico-config")
		if err == nil {
			for _, key := range []string{"bpfEnabled", "FELIX_BPFENABLED"} {
				if val, ok := cm[key]; ok {
					lower := strings.ToLower(strings.TrimSpace(val))
					return lower == "true" || lower == "1", ns + "/calico-config " + key + "=" + val, ""
				}
			}
			for _, key := range []string{"linuxDataplane", "dataplane"} {
				if strings.EqualFold(strings.TrimSpace(cm[key]), "BPF") {
					return true, ns + "/calico-config " + key + "=BPF", ""
				}
			}
		} else if !errors.Is(err, apiStatus(404)) {
			return false, "", "读取 " + ns + "/calico-config 失败：" + err.Error()
		}
	}
	return false, "Calico 默认数据面", ""
}

var (
	prometheusAddrPattern = regexp.MustCompile(`(?i)(?:--)?prometheus-serve-addr(?:=|\s+)([^\s"']+)`)
	terwayVersionPattern  = regexp.MustCompile(`(?i)terway:v?(\d+)\.(\d+)\.(\d+)`)
)

func terwayNodeModes(nodesRaw []byte) (shared, exclusive, total int) {
	var list struct{ Items []object }
	if len(nodesRaw) == 0 || json.Unmarshal(nodesRaw, &list) != nil {
		return
	}
	for _, node := range list.Items {
		meta := obj(node["metadata"])
		if obj(meta["labels"])["kubernetes.io/os"] != "linux" || meta["deletionTimestamp"] != nil {
			continue
		}
		total++
		if terwayNodeExclusive(node) {
			exclusive++
		} else {
			shared++
		}
	}
	return
}

func terwayNodeExclusive(node object) bool {
	meta := obj(node["metadata"])
	labels := obj(meta["labels"])
	if v, ok := labels["k8s.aliyun.com/exclusive-mode-eni-type"]; ok && strings.EqualFold(strings.TrimSpace(str(v)), "eniOnly") {
		return true
	}
	status := obj(node["status"])
	for _, field := range []string{"allocatable", "capacity"} {
		res := obj(status[field])
		if v, ok := res["aliyun/eni"]; ok {
			q := strings.TrimSpace(str(v))
			if q != "" && q != "0" {
				return true
			}
		}
	}
	return false
}

func terwayDaemonSetFlags(dsRaw []byte) (hasENI, hasENIIP bool) {
	var list struct{ Items []object }
	if len(dsRaw) == 0 || json.Unmarshal(dsRaw, &list) != nil {
		return
	}
	for _, ds := range list.Items {
		meta := obj(ds["metadata"])
		name, ns := str(meta["name"]), str(meta["namespace"])
		if ns == "" {
			ns = "kube-system"
		}
		podSpec := obj(obj(obj(ds["spec"])["template"])["spec"])
		id, _ := classifyCNI(name, arr(podSpec["containers"]), obj(meta["labels"]))
		if id != "terway" {
			continue
		}
		lower := strings.ToLower(name)
		switch {
		case strings.Contains(lower, "eniip"):
			hasENIIP = true
		case strings.Contains(lower, "eni"):
			hasENI = true
		}
	}
	return
}

func terwayVersion(containers []any) string {
	for _, c := range containers {
		if m := terwayVersionPattern.FindStringSubmatch(str(obj(c)["image"])); len(m) == 4 {
			return "v" + m[1] + "." + m[2] + "." + m[3]
		}
	}
	return ""
}

func terwayVersionAtLeast(version string, wantMajor, wantMinor, wantPatch int) bool {
	v := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(version)), "v")
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return false
	}
	major, minor, patch := atoiSafe(parts[0]), atoiSafe(parts[1]), 0
	if len(parts) > 2 {
		patch = atoiSafe(parts[2])
	}
	if major == 0 && minor == 0 {
		return false
	}
	if major != wantMajor {
		return major > wantMajor
	}
	if minor != wantMinor {
		return minor > wantMinor
	}
	return patch >= wantPatch
}

func sortedCMKeys(cm map[string]string) []string {
	keys := make([]string, 0, len(cm))
	for k := range cm {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func findConfigString(cm map[string]string, key string) (string, bool, string) {
	for _, k := range sortedCMKeys(cm) {
		if strings.EqualFold(k, key) {
			return strings.TrimSpace(cm[k]), true, k
		}
	}
	for _, k := range sortedCMKeys(cm) {
		var parsed any
		if json.Unmarshal([]byte(cm[k]), &parsed) != nil {
			continue
		}
		if value, ok, path := findStringByKey(parsed, key); ok {
			return strings.TrimSpace(value), true, k + ":" + path
		}
	}
	return "", false, ""
}

func findStringByKey(value any, key string) (string, bool, string) {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if strings.EqualFold(k, key) {
				if s, ok := v[k].(string); ok {
					return s, true, k
				}
			}
		}
		for _, k := range keys {
			if s, ok, path := findStringByKey(v[k], key); ok {
				return s, true, k + "." + path
			}
		}
	case []any:
		for i, item := range v {
			if s, ok, path := findStringByKey(item, key); ok {
				return s, true, strconv.Itoa(i) + "." + path
			}
		}
	}
	return "", false, ""
}

func parseBoolText(raw string) (bool, bool) {
	switch strings.ToLower(strings.Trim(strings.TrimSpace(raw), `"'`)) {
	case "true", "1", "yes":
		return true, true
	case "false", "0", "no":
		return false, true
	}
	return false, false
}

func normalizeTerwayVirtualType(raw string) string {
	v := strings.ToLower(strings.TrimSpace(strings.Trim(raw, `"'`)))
	return strings.NewReplacer("-", "", "_", "", " ", "").Replace(v)
}

func parsePrometheusAddr(args string) string {
	if strings.TrimSpace(args) == "" {
		return ""
	}
	m := prometheusAddrPattern.FindStringSubmatch(args)
	if len(m) != 2 {
		return ""
	}
	return strings.Trim(strings.TrimSpace(m[1]), `"'`)
}

func inspectTerway(ctx context.Context, readConfig configMapReader, candidate *cniCandidate, nodesRaw, dsRaw []byte, kernel object) (string, object, object, string, []string) {
	warnings := []string{}
	sharedNodes, exclusiveNodes, totalNodes := terwayNodeModes(nodesRaw)
	hasENI, hasENIIP := terwayDaemonSetFlags(dsRaw)
	eniMode, eniModeLabel, modeDetail := "unknown", "未识别", "未能判断 Terway 共享 / 独占 ENI 模式"
	switch {
	case hasENI && hasENIIP:
		eniMode, eniModeLabel = "mixed", "共享 + 独占 ENI"
		modeDetail = "同时发现 DaemonSet kube-system/terway-eni 与 terway-eniip，按共享 + 独占混合 ENI 处理"
	case hasENI:
		eniMode, eniModeLabel = "exclusive", "独占 ENI"
		modeDetail = "发现旧版 DaemonSet kube-system/terway-eni，按独占 ENI 模式处理"
	case exclusiveNodes > 0 && sharedNodes > 0:
		eniMode, eniModeLabel = "mixed", "共享 + 独占 ENI"
		modeDetail = "节点检测：" + strconv.Itoa(sharedNodes) + " 个共享 ENI、" + strconv.Itoa(exclusiveNodes) + " 个独占 ENI（exclusive-mode-eni-type=eniOnly 或 allocatable 含 aliyun/eni）"
	case exclusiveNodes > 0 && totalNodes > 0:
		eniMode, eniModeLabel = "exclusive", "独占 ENI"
		modeDetail = "节点检测：" + strconv.Itoa(exclusiveNodes) + " 个节点均带独占 ENI 标记（exclusive-mode-eni-type=eniOnly 或 allocatable 含 aliyun/eni）"
	case sharedNodes > 0:
		eniMode, eniModeLabel = "shared", "共享 ENI"
		modeDetail = "节点检测：" + strconv.Itoa(sharedNodes) + " 个节点为共享 ENI 模式"
	case hasENIIP:
		eniMode, eniModeLabel = "shared", "共享 ENI"
		modeDetail = "发现 DaemonSet kube-system/terway-eniip，按共享 ENI 模式处理（节点明细缺失）"
	default:
		warnings = append(warnings, "未能从 DaemonSet 名称或节点标签/可分配资源判断 Terway 共享 / 独占 ENI 模式")
	}

	version := terwayVersion(candidate.Containers)
	var cm map[string]string
	configRead := false
	if readConfig == nil {
		warnings = append(warnings, "无法读取 kube-system/eni-config，Terway 数据面与 NetworkPolicy 状态无法确认")
	} else {
		ns := candidate.Namespace
		if ns == "" || !valid.MatchString(ns) {
			ns = "kube-system"
		}
		var err error
		cm, err = readConfig(ctx, ns, "eni-config")
		if err == nil {
			configRead = true
		} else if errors.Is(err, apiStatus(404)) {
			warnings = append(warnings, "未找到 "+ns+"/eni-config，Terway 数据面与 NetworkPolicy 状态无法确认")
		} else {
			warnings = append(warnings, "读取 "+ns+"/eni-config 失败："+err.Error())
		}
	}

	virtualRaw, virtualSource := "", ""
	var policyDisabled *bool
	policySource := ""
	ciliumArgs, ciliumArgsSource := "", ""
	var legacyEBPF *bool
	legacySource := ""
	if configRead {
		if raw, ok, src := findConfigString(cm, "eniip_virtual_type"); ok {
			virtualRaw, virtualSource = raw, "eni-config "+src
		}
		if raw, ok, src := findConfigString(cm, "disable_network_policy"); ok {
			if parsed, validBool := parseBoolText(raw); validBool {
				policyDisabled = &parsed
				policySource = "eni-config " + src + "=" + raw
			}
		}
		if raw, ok, src := findConfigString(cm, "cilium_args"); ok && strings.TrimSpace(raw) != "" {
			ciliumArgs, ciliumArgsSource = raw, "eni-config "+src
		}
		if virtualRaw == "" {
			if val, ok, key := scanConfigMapBool(cm, "ebpf"); ok {
				legacyEBPF = &val
				legacySource = "eni-config " + key
			}
		}
	}
	virtualType := normalizeTerwayVirtualType(virtualRaw)

	metrics := object{"applicable": false, "enabled": false, "endpoint": "", "detail": "Terway 仅在 DataPath V2（复用 Cilium Agent）时提供 BPF map 指标；当前未检测到 DataPath V2 配置"}
	if virtualType == "datapathv2" {
		metrics["applicable"] = true
		if addr := parsePrometheusAddr(ciliumArgs); addr != "" {
			metrics["enabled"] = true
			metrics["endpoint"] = addr
			metrics["detail"] = "已通过 " + ciliumArgsSource + " 配置 prometheus-serve-addr=" + addr + "，可采集 Cilium Agent / BPF map 指标（不含服务间流量拓扑）"
		} else {
			metrics["detail"] = "DataPath V2 默认不开启 Prometheus 指标端口；可在 eni-config 的 cilium_args 添加 --prometheus-serve-addr=:9962 并重启 terway-eniip 后采集 Cilium Agent / BPF map 指标"
		}
	}

	sharedActive := eniMode == "shared" || eniMode == "mixed"
	var sharedEBPF *bool
	sharedMode := "共享 ENI"
	sharedSource := ""
	sharedDetail := "未能读取 eni-config，无法确认共享 ENI 是否启用 DataPath V2 / IPvlan+eBPF"
	if configRead {
		switch {
		case virtualType == "datapathv2":
			v := true
			sharedEBPF, sharedMode, sharedSource = &v, "共享 ENI · DataPath V2", virtualSource
			sharedDetail = "共享 ENI 节点配置 eniip_virtual_type=datapathv2（" + virtualSource + "），启用 DataPath V2：eBPF 加速 Service / Pod 转发，并由 eBPF 实现 NetworkPolicy"
			if sharedActive {
				if lowest, _ := kernel["lowest"].(string); lowest != "" && kernel["datapathV2Capable"] != true {
					warnings = append(warnings, "检测到 DataPath V2，但最低节点内核 "+lowest+" 低于官方要求的 5.10，请核对节点系统镜像与内核")
				}
			}
		case virtualType == "ipvlan":
			v := true
			sharedEBPF, sharedMode, sharedSource = &v, "共享 ENI · IPvlan + eBPF", virtualSource
			sharedDetail = "共享 ENI 节点配置 eniip_virtual_type=ipvlan（" + virtualSource + "），使用旧版 IPvlan + eBPF 加速（Terway v1.7 及更早版本创建集群时可选）"
			if sharedActive {
				if lowest, _ := kernel["lowest"].(string); lowest != "" && kernel["ebpfCapable"] != true {
					warnings = append(warnings, "检测到 IPvlan + eBPF，但最低节点内核 "+lowest+" 低于官方要求的 4.19")
				}
				if terwayVersionAtLeast(version, 1, 8, 0) {
					warnings = append(warnings, "当前 Terway "+version+" 仍配置为 IPvlan；官方已将 IPvlan 模式标记为废弃，节点重启后会向 DataPath V2 演进，请以实际数据面为准")
				}
			}
		case virtualType == "veth":
			v := false
			sharedEBPF, sharedMode, sharedSource = &v, "共享 ENI", virtualSource
			sharedDetail = "共享 ENI 常规模式（eniip_virtual_type=veth），未启用 DataPath V2 / IPvlan+eBPF 加速"
		case virtualRaw != "":
			sharedMode, sharedSource = "共享 ENI · "+virtualRaw, virtualSource
			sharedDetail = "eni-config 返回未识别的 eniip_virtual_type=" + virtualRaw + "，无法确认 eBPF 加速状态"
		case legacyEBPF != nil:
			sharedEBPF, sharedSource = legacyEBPF, legacySource
			if *legacyEBPF {
				sharedMode = "共享 ENI · eBPF"
				sharedDetail = "eni-config 旧版 eBPF 开关已启用（" + legacySource + "），按旧版 IPvlan + eBPF 加速处理"
			} else {
				sharedMode = "共享 ENI"
				sharedDetail = "eni-config 旧版 eBPF 开关为关闭（" + legacySource + "），未启用 eBPF 加速"
			}
		default:
			sharedSource = "eni-config"
			sharedDetail = "eni-config 未返回 eniip_virtual_type，无法确认共享 ENI 是否启用 DataPath V2 / IPvlan+eBPF（不再以缺少 enable_ebpf 判定为未启用）"
		}
	}

	var npEnabled any
	npMode := "unknown"
	npDetail := "未能读取 eni-config，无法确认 NetworkPolicy 状态"
	if eniMode == "exclusive" {
		npEnabled = false
		npMode = "unsupported"
		npDetail = "独占 ENI 模式不支持 Kubernetes NetworkPolicy"
	} else if configRead {
		switch {
		case policyDisabled == nil:
			npDetail = "eni-config 未返回 disable_network_policy，无法确认 NetworkPolicy 状态"
		case *policyDisabled:
			npEnabled = false
			npMode = "disabled"
			npDetail = policySource + "，共享 ENI 的 NetworkPolicy 已关闭"
			if eniMode == "mixed" {
				npDetail += "；独占 ENI 节点本身不支持 NetworkPolicy"
			} else if eniMode == "unknown" {
				npDetail = policySource + "，NetworkPolicy 已关闭"
			}
		default:
			npEnabled = true
			npMode = "iptables"
			npDetail = policySource + "，NetworkPolicy 已开启"
			switch {
			case virtualType == "datapathv2":
				npMode = "eBPF"
				npDetail += "；DataPath V2 下由 eBPF 实现"
			case terwayVersionAtLeast(version, 1, 9, 2):
				npMode = "eBPF / iptables"
				npDetail += "；Terway " + version + " 新建共享 ENI 集群默认由 eBPF 实现并自动开启 DataPath V2，存量集群按创建版本区分，需结合数据面确认"
			}
			if eniMode == "mixed" {
				npDetail += "；仅共享 ENI 节点生效，独占 ENI 节点不支持 NetworkPolicy"
			} else if eniMode == "unknown" {
				npDetail += "；共享 / 独占 ENI 模式未识别，实际生效范围需结合节点确认"
			}
		}
	}
	np := object{"enabled": npEnabled, "mode": npMode, "source": policySource, "detail": npDetail}

	ebpf := object{"enabled": nil, "source": "", "detail": "未能确认 Terway eBPF 状态"}
	cniMode := "ENI（模式未识别）"
	switch eniMode {
	case "exclusive":
		cniMode = "独占 ENI"
		ebpf["enabled"] = false
		ebpf["source"] = "Terway 独占 ENI"
		detail := "独占 ENI 模式不支持 eBPF 网络加速，也不支持 NetworkPolicy（" + modeDetail + "）"
		if virtualType == "datapathv2" || virtualType == "ipvlan" || (legacyEBPF != nil && *legacyEBPF) {
			detail += "；eni-config 中的加速配置仅适用于共享 ENI 节点，不会在独占 ENI 节点生效"
		}
		ebpf["detail"] = detail
	case "shared":
		cniMode = sharedMode
		ebpf["source"] = sharedSource
		if sharedEBPF != nil {
			ebpf["enabled"] = *sharedEBPF
			ebpf["detail"] = sharedDetail
		} else {
			ebpf["detail"] = sharedDetail
		}
	case "mixed":
		cniMode = "共享 ENI + 独占 ENI"
		ebpf["source"] = sharedSource
		if sharedEBPF != nil {
			ebpf["enabled"] = *sharedEBPF
			if *sharedEBPF {
				ebpf["detail"] = "混合 ENI 模式：共享 ENI 节点" + sharedDetail + "；独占 ENI 节点不支持 eBPF 加速与 NetworkPolicy"
			} else {
				ebpf["detail"] = "混合 ENI 模式：共享 ENI 节点未启用 eBPF 加速（" + sharedDetail + "）；独占 ENI 节点同样不支持 eBPF 与 NetworkPolicy"
			}
		} else {
			ebpf["source"] = "Terway 共享 + 独占 ENI"
			ebpf["detail"] = "混合 ENI 模式：独占 ENI 节点不支持 eBPF；共享 ENI 节点 eBPF 状态无法确认（" + sharedDetail + "）"
		}
	default:
		detail := "未能确认 Terway 共享 / 独占 ENI 模式；" + sharedDetail
		if sharedEBPF != nil && *sharedEBPF {
			detail += "；配置显示已启用共享 ENI 加速，但无法确认是否作用于实际节点"
		}
		ebpf["detail"] = detail
	}

	acceleration := "无法确认"
	switch eniMode {
	case "exclusive":
		acceleration = "不支持（独占 ENI）"
	case "shared", "mixed":
		switch {
		case virtualType == "datapathv2":
			acceleration = "DataPath V2"
		case virtualType == "ipvlan":
			acceleration = "IPvlan + eBPF（旧版）"
		case virtualType == "veth":
			acceleration = "常规 ENI（veth）"
		case virtualRaw != "":
			acceleration = virtualRaw
		case legacyEBPF != nil && *legacyEBPF:
			acceleration = "IPvlan + eBPF（旧版开关）"
		case legacyEBPF != nil:
			acceleration = "常规 ENI"
		}
		if eniMode == "mixed" {
			if acceleration == "无法确认" {
				acceleration = "无法确认（仅共享 ENI 节点可启用）"
			} else {
				acceleration += "（仅共享 ENI 节点）"
			}
		}
	}

	terway := object{
		"eniMode":       eniMode,
		"eniModeLabel":  eniModeLabel,
		"eniModeDetail": modeDetail,
		"version":       version,
		"virtualType":   virtualRaw,
		"acceleration":  acceleration,
		"networkPolicy": np,
		"metrics":       metrics,
	}
	hubbleDetail := "Terway 默认不部署 Cilium Hubble，不提供服务间流量拓扑；DataPath V2 仅复用 Cilium Agent 指标（可在 eni-config cilium_args 配置 --prometheus-serve-addr=:9962 采集 BPF map 指标）"
	return cniMode, ebpf, terway, hubbleDetail, warnings
}

func scanConfigMapBool(cm map[string]string, keyPart string) (bool, bool, string) {
	for key, raw := range cm {
		var parsed any
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			if value, ok, path := findBoolByKey(parsed, keyPart); ok {
				return value, true, key + ":" + path
			}
		}
		if strings.Contains(strings.ToLower(key), keyPart) {
			lower := strings.ToLower(strings.TrimSpace(raw))
			if lower == "true" || lower == "1" {
				return true, true, key
			}
			if lower == "false" || lower == "0" {
				return false, true, key
			}
		}
	}
	return false, false, ""
}

func findBoolByKey(value any, keyPart string) (bool, bool, string) {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if strings.Contains(strings.ToLower(key), keyPart) {
				switch t := item.(type) {
				case bool:
					return t, true, key
				case string:
					lower := strings.ToLower(strings.TrimSpace(t))
					if lower == "true" || lower == "1" {
						return true, true, key
					}
					if lower == "false" || lower == "0" {
						return false, true, key
					}
				}
			}
			if b, ok, path := findBoolByKey(item, keyPart); ok {
				return b, true, key + "." + path
			}
		}
	case []any:
		for _, item := range v {
			if b, ok, path := findBoolByKey(item, keyPart); ok {
				return b, true, path
			}
		}
	}
	return false, false, ""
}

func inspectFlannelBackend(ctx context.Context, readConfig configMapReader, namespace string) string {
	if readConfig == nil {
		return ""
	}
	ns := namespace
	if ns == "" || !valid.MatchString(ns) {
		ns = "kube-system"
	}
	for _, name := range []string{"kube-flannel-cfg", "flannel-cfg"} {
		cm, err := readConfig(ctx, ns, name)
		if err != nil {
			continue
		}
		var conf struct {
			Backend struct {
				Type string `json:"Type"`
			} `json:"Backend"`
		}
		if json.Unmarshal([]byte(cm["net-conf.json"]), &conf) == nil && conf.Backend.Type != "" {
			return strings.ToLower(conf.Backend.Type)
		}
	}
	return ""
}

func detectServiceMesh(podsRaw []byte) ([]string, string) {
	found := map[string]bool{}
	evidence := []string{}
	seenEvidence := map[string]bool{}
	var list struct{ Items []object }
	if len(podsRaw) == 0 || json.Unmarshal(podsRaw, &list) != nil {
		return []string{}, ""
	}
	for _, pod := range list.Items {
		meta := obj(pod["metadata"])
		ns, name := str(meta["namespace"]), str(meta["name"])
		labels, annotations := obj(meta["labels"]), obj(meta["annotations"])
		containers := arr(obj(pod["spec"])["containers"])
		hasContainer := func(want string) bool {
			for _, c := range containers {
				if str(obj(c)["name"]) == want {
					return true
				}
			}
			return false
		}
		if hasContainer("istio-proxy") || labels["security.istio.io/tlsMode"] != nil || annotations["sidecar.istio.io/status"] != nil || (ns == "istio-system" && strings.Contains(strings.ToLower(name), "istiod")) {
			found["Istio"] = true
			if ev := "Pod " + ns + "/" + name; !seenEvidence[ev] && len(evidence) < 4 {
				seenEvidence[ev] = true
				evidence = append(evidence, ev)
			}
		}
		if hasContainer("linkerd-proxy") || labels["linkerd.io/proxy-version"] != nil || labels["linkerd.io/control-plane-component"] != nil {
			found["Linkerd"] = true
			if ev := "Pod " + ns + "/" + name; !seenEvidence[ev] && len(evidence) < 4 {
				seenEvidence[ev] = true
				evidence = append(evidence, ev)
			}
		}
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	detail := ""
	if len(evidence) > 0 {
		detail = "检测到 " + strings.Join(names, "、") + "（例如 " + strings.Join(evidence, "；") + "）"
	}
	return names, detail
}

func topologyReadiness(candidate *cniCandidate, ebpf, hubble object, mesh []string) (level, mode, label, detail string) {
	hubbleEnabled, _ := hubble["enabled"].(bool)
	hubbleMetrics, _ := hubble["metrics"].(bool)
	ebpfEnabled, ebpfKnown := ebpf["enabled"].(bool)
	cniID := ""
	if candidate != nil {
		cniID = candidate.ID
	}
	switch {
	case cniID == "cilium" && hubbleEnabled && hubbleMetrics:
		return "full", "hubble", "支持完整业务流量拓扑", "检测到 Cilium + Hubble 指标，可复用现有观测数据生成服务间流量走向；安装监控套件后接入 VictoriaMetrics / vmagent 即可使用。"
	case cniID == "cilium" && hubbleEnabled:
		return "partial", "hubble", "需启用 Hubble 指标", "检测到 Cilium 与 Hubble，但 cilium-config 未配置 hubble-metrics；补充指标导出后可生成完整业务流量拓扑。"
	case len(mesh) > 0:
		return "mesh", "mesh", "可生成服务网格拓扑", "检测到 " + strings.Join(mesh, "、") + "，可复用网格指标生成服务间调用拓扑；需确认对应指标已被监控套件采集。"
	case candidate == nil:
		return "unknown", "unknown", "未识别网络插件", "未识别到主流网络插件，无法判断 eBPF 数据面；请结合网络插件卡片核对 CNI 类型。"
	case cniID == "cilium":
		return "partial", "ebpf", "需启用 Hubble", "检测到 Cilium eBPF 数据面，但 Hubble 未启用或状态未知；启用 Hubble 及指标采集后可生成完整业务流量拓扑。"
	case cniID == "terway" && !ebpfKnown:
		return "basic", "metrics", "需确认 Terway 数据面", "未能确认 Terway 共享 / 独占 ENI 模式或 eni-config 中的 eniip_virtual_type；当前仅能按基础网络指标评估，请核对网络插件卡片与官方配置说明。"
	case cniID == "terway" && ebpfEnabled:
		return "partial", "ebpf", "需补充流量采集", "检测到 Terway 共享 ENI 的 eBPF 数据面（DataPath V2 / IPvlan+eBPF），但 Terway 默认不提供 Hubble 服务间流量拓扑；DataPath V2 可在 eni-config 的 cilium_args 配置 --prometheus-serve-addr=:9962 采集 Cilium Agent 与 BPF map 指标，完整业务拓扑仍需服务网格或额外 eBPF 采集器。"
	case cniID == "terway":
		return "basic", "metrics", "仅支持基础网络指标", "当前 Terway 未启用 eBPF 加速（常规共享 ENI 或独占 ENI），仅能基于节点 / Pod 指标展示基础网络流量；如需服务间调用关系，请接入服务网格或独立 eBPF 采集器。"
	case ebpfEnabled:
		return "partial", "ebpf", "需补充流量采集", "检测到 eBPF 数据面，但当前插件未提供服务级流量指标；完整业务拓扑仍需 Hubble、服务网格或额外 eBPF 采集器。"
	default:
		return "basic", "metrics", "仅支持基础网络指标", "未检测到 eBPF 数据面或服务网格；当前仅能基于节点 / Pod 指标展示基础网络流量，无法还原服务间调用关系。如需服务拓扑，请接入 Cilium Hubble、服务网格或独立 eBPF 采集器。"
	}
}
