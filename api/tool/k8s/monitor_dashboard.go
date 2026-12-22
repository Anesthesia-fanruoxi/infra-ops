package k8s

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
)

// Keep high-cardinality container series inside VictoriaMetrics.
// Each panel is tagged with label `panel` so one instant query can feed the overview.
const dashboardQuery = `label_set(max by(node)(kube_node_status_condition{condition="Ready",status="true"}),"panel","ready")
or label_set(100*(1-avg by(node)(rate(node_cpu_seconds_total{job="node-exporter",mode="idle"}[2m]))),"panel","cpu")
or label_set(100*(1-max by(node)(node_memory_MemAvailable_bytes{job="node-exporter"})/max by(node)(node_memory_MemTotal_bytes{job="node-exporter"})),"panel","memory")
or label_set(max by(node)(node_memory_MemTotal_bytes{job="node-exporter"}),"panel","memTotal")
or label_set(max by(node)(node_memory_MemAvailable_bytes{job="node-exporter"}),"panel","memAvail")
or label_set(count by(node)(node_cpu_seconds_total{job="node-exporter",mode="idle"}),"panel","cores")
or label_set(max by(node)(node_load1{job="node-exporter"}),"panel","load")
or label_set(max by(node)(time()-node_boot_time_seconds{job="node-exporter"}),"panel","uptime")
or label_set(count by(node)(kube_pod_info{node!=""}),"panel","pods")
or label_set(max by(node)(kube_node_status_allocatable{resource="pods"}),"panel","podsAlloc")
or label_set(sum by(phase)(kube_pod_status_phase),"panel","phase")
or label_set(sum(increase(kube_pod_container_status_restarts_total[1h])),"panel","restarts")
or label_set(topk(20,sum by(namespace,pod)(increase(kube_pod_container_status_restarts_total[1h])) > 0),"panel","restart")
or label_set(topk(20,max by(namespace,pod,reason)(kube_pod_container_status_waiting_reason{reason!="ContainerCreating",reason!="PodInitializing"}) > 0),"panel","waiting")
or label_set(topk(20,max by(namespace,pod,phase)(kube_pod_status_phase{phase=~"Pending|Failed|Unknown"}) > 0),"panel","abnormal")
or label_set(topk(20,sum by(namespace,pod)(rate(container_cpu_usage_seconds_total{job="cadvisor",pod!="",container!="",container!="POD"}[2m]))*1000),"panel","podCPU")
or label_set(topk(20,sum by(namespace,pod)(container_memory_working_set_bytes{job="cadvisor",pod!="",container!="",container!="POD"})/1048576),"panel","podMemory")
or label_set(100*(1-max by(node)(node_filesystem_avail_bytes{job="node-exporter",mountpoint="/",fstype!~"tmpfs|devtmpfs|overlay|squashfs|autofs|proc|procfs|sysfs|cgroup2?|mqueue|hugetlbfs|debugfs|tracefs|fusectl|pstore|configfs|rpc_pipefs|nsfs|binfmt_misc|securityfs|selinuxfs|fuse.*|ramfs|rootfs",device!~"loop.*|ram.*|sr.*|fd.*|zram.*"})/max by(node)(node_filesystem_size_bytes{job="node-exporter",mountpoint="/",fstype!~"tmpfs|devtmpfs|overlay|squashfs|autofs|proc|procfs|sysfs|cgroup2?|mqueue|hugetlbfs|debugfs|tracefs|fusectl|pstore|configfs|rpc_pipefs|nsfs|binfmt_misc|securityfs|selinuxfs|fuse.*|ramfs|rootfs",device!~"loop.*|ram.*|sr.*|fd.*|zram.*"})),"panel","diskPct")
or label_set(max by(node)(node_filesystem_size_bytes{job="node-exporter",mountpoint="/",fstype!~"tmpfs|devtmpfs|overlay|squashfs|autofs|proc|procfs|sysfs|cgroup2?|mqueue|hugetlbfs|debugfs|tracefs|fusectl|pstore|configfs|rpc_pipefs|nsfs|binfmt_misc|securityfs|selinuxfs|fuse.*|ramfs|rootfs",device!~"loop.*|ram.*|sr.*|fd.*|zram.*"}),"panel","diskSize")
or label_set(max by(node)(node_filesystem_avail_bytes{job="node-exporter",mountpoint="/",fstype!~"tmpfs|devtmpfs|overlay|squashfs|autofs|proc|procfs|sysfs|cgroup2?|mqueue|hugetlbfs|debugfs|tracefs|fusectl|pstore|configfs|rpc_pipefs|nsfs|binfmt_misc|securityfs|selinuxfs|fuse.*|ramfs|rootfs",device!~"loop.*|ram.*|sr.*|fd.*|zram.*"}),"panel","diskAvail")
or label_set(max by(node)(kubelet_cert_expiry_timestamp_seconds),"panel","certExpiry")
or label_set(topk(10,100*(1-max by(node,device,mountpoint)(node_filesystem_avail_bytes{job="node-exporter",fstype!~"tmpfs|devtmpfs|overlay|squashfs|autofs|proc|procfs|sysfs|cgroup2?|mqueue|hugetlbfs|debugfs|tracefs|fusectl|pstore|configfs|rpc_pipefs|nsfs|binfmt_misc|securityfs|selinuxfs|fuse.*|ramfs|rootfs",device!~"loop.*|ram.*|sr.*|fd.*|zram.*",mountpoint!~"/run(/.*)?|/var/lib/(docker|containerd|kubelet|etcd)(/.*)?|/snap(/.*)?"})/max by(node,device,mountpoint)(node_filesystem_size_bytes{job="node-exporter",fstype!~"tmpfs|devtmpfs|overlay|squashfs|autofs|proc|procfs|sysfs|cgroup2?|mqueue|hugetlbfs|debugfs|tracefs|fusectl|pstore|configfs|rpc_pipefs|nsfs|binfmt_misc|securityfs|selinuxfs|fuse.*|ramfs|rootfs",device!~"loop.*|ram.*|sr.*|fd.*|zram.*",mountpoint!~"/run(/.*)?|/var/lib/(docker|containerd|kubelet|etcd)(/.*)?|/snap(/.*)?"}))),"panel","diskTop")
or label_set(sum by(node)(rate(container_network_receive_bytes_total{job="cadvisor",id="/",interface!~"lo|veth.*|docker.*|br-.*|cali.*|cni.*|flannel.*|weave.*|tunl.*|kube-ipvs.*|virbr.*|vnet.*|tap.*|nlmon.*|dummy.*|ifb.*|vxlan.*|lxc.*"}[2m])),"panel","rx")
or label_set(sum by(node)(rate(container_network_transmit_bytes_total{job="cadvisor",id="/",interface!~"lo|veth.*|docker.*|br-.*|cali.*|cni.*|flannel.*|weave.*|tunl.*|kube-ipvs.*|virbr.*|vnet.*|tap.*|nlmon.*|dummy.*|ifb.*|vxlan.*|lxc.*"}[2m])),"panel","tx")
or label_set(topk(10,sum by(node)(rate(container_network_receive_bytes_total{job="cadvisor",id="/",interface!~"lo|veth.*|docker.*|br-.*|cali.*|cni.*|flannel.*|weave.*|tunl.*|kube-ipvs.*|virbr.*|vnet.*|tap.*|nlmon.*|dummy.*|ifb.*|vxlan.*|lxc.*"}[2m]))),"panel","rxTop")
or label_set(topk(10,sum by(node)(rate(container_network_transmit_bytes_total{job="cadvisor",id="/",interface!~"lo|veth.*|docker.*|br-.*|cali.*|cni.*|flannel.*|weave.*|tunl.*|kube-ipvs.*|virbr.*|vnet.*|tap.*|nlmon.*|dummy.*|ifb.*|vxlan.*|lxc.*"}[2m]))),"panel","txTop")
or label_set(max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_capacity_bytes),"panel","volumeSize")
or label_set(max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_used_bytes),"panel","volumeUsed")
or label_set(max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_available_bytes),"panel","volumeAvail")
or label_set(max by(node,resource)(kube_node_status_capacity{resource=~"cpu|memory"}),"panel","capacity")
or label_set(max by(node,resource)(kube_node_status_allocatable{resource=~"cpu|memory"}),"panel","alloc")
or label_set(sum by(node,resource)(kube_pod_container_resource_requests{node!="",resource=~"cpu|memory"} and on(namespace,pod) (kube_pod_status_phase{phase=~"Running|Pending"} == 1)),"panel","requests")
or label_set(sum by(node,resource)(kube_pod_container_resource_limits{node!="",resource=~"cpu|memory"} and on(namespace,pod) (kube_pod_status_phase{phase=~"Running|Pending"} == 1)),"panel","limits")`

func (v connection) dashboard(ctx context.Context, proxy string) (map[string][]object, error) {
	samples, err := v.vmInstant(ctx, proxy, dashboardQuery)
	if err != nil {
		return nil, err
	}
	panels := map[string][]object{}
	for _, sample := range samples {
		if !sample.Valid {
			continue
		}
		m := sample.Metric
		key := m["panel"]
		if key == "" {
			continue
		}
		row := object{"value": sample.Value}
		for _, label := range []string{"node", "namespace", "pod", "phase", "reason", "resource", "persistentvolumeclaim", "device", "mountpoint", "fstype"} {
			if m[label] != "" {
				row[label] = m[label]
			}
		}
		panels[key] = append(panels[key], row)
	}
	for _, pair := range [][3]string{{"volumeUsed", "volumeSize", "volume"}, {"requests", "alloc", "requestRatio"}, {"limits", "alloc", "limitRatio"}} {
		sizes := map[string]float64{}
		for _, row := range panels[pair[1]] {
			sizes[monitorIdentity(row)] = row["value"].(float64)
		}
		for _, row := range panels[pair[0]] {
			size := sizes[monitorIdentity(row)]
			if size <= 0 {
				continue
			}
			ratio := object{}
			for key, value := range row {
				ratio[key] = value
			}
			ratio["value"] = row["value"].(float64) / size * 100
			panels[pair[2]] = append(panels[pair[2]], ratio)
		}
	}
	return panels, nil
}

func monitorIdentity(row object) string {
	key := str(row["node"])
	if ns := str(row["namespace"]); ns != "" {
		key = ns + "/" + str(row["persistentvolumeclaim"])
	}
	for _, label := range []string{"device", "resource", "mountpoint"} {
		if v := str(row[label]); v != "" {
			key += " " + v
		}
	}
	return key
}

// 保留原始 JSON 数值解析的兼容辅助（用于旧版报告读取）。
func parseFinite(raw json.RawMessage) (float64, bool) {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}
