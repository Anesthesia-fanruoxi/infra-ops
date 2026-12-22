package k8s

import (
	"context"
	"sort"
	"strconv"
)

// Use one row per current Pod. Joining by both labels keeps identical names in different namespaces distinct.
func (v connection) namespaceView(ctx context.Context, proxy, ns string) object {
	selector := "namespace=" + strconv.Quote(ns)
	panels, warnings := v.runPanels(ctx, proxy, append(podResourceQueries(selector),
		panelExpr("rx", `sum by(namespace,pod)(rate(container_network_receive_bytes_total{job="cadvisor",`+selector+`,pod!="",interface!="lo"}[2m]))`),
		panelExpr("tx", `sum by(namespace,pod)(rate(container_network_transmit_bytes_total{job="cadvisor",`+selector+`,pod!="",interface!="lo"}[2m]))`),
	))
	resources, notes := v.runPanels(ctx, proxy, []namedExpr{
		panelExpr("deployDesired", `max by(namespace,deployment)(kube_deployment_spec_replicas{`+selector+`})`),
		panelExpr("deployReady", `max by(namespace,deployment)(kube_deployment_status_replicas_ready{`+selector+`})`),
		panelExpr("stsDesired", `max by(namespace,statefulset)(kube_statefulset_replicas{`+selector+`})`),
		panelExpr("stsReady", `max by(namespace,statefulset)(kube_statefulset_status_replicas_ready{`+selector+`})`),
		panelExpr("dsDesired", `max by(namespace,daemonset)(kube_daemonset_status_desired_number_scheduled{`+selector+`})`),
		panelExpr("dsReady", `max by(namespace,daemonset)(kube_daemonset_status_number_ready{`+selector+`})`),
		panelExpr("pvcInfo", `max by(namespace,persistentvolumeclaim,storageclass)(kube_persistentvolumeclaim_info{`+selector+`})`),
		panelExpr("pvcPhase", `max by(namespace,persistentvolumeclaim,phase)(kube_persistentvolumeclaim_status_phase{`+selector+`} == 1)`),
		panelExpr("pvcRequested", `max by(namespace,persistentvolumeclaim)(kube_persistentvolumeclaim_resource_requests_storage_bytes{`+selector+`})`),
		panelExpr("pvcCapacity", `max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_capacity_bytes{`+selector+`})`),
		panelExpr("pvcUsed", `max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_used_bytes{`+selector+`})`),
		panelExpr("quotaHard", `max by(namespace,resourcequota,resource)(kube_resourcequota{`+selector+`,type="hard"})`),
		panelExpr("quotaUsed", `max by(namespace,resourcequota,resource)(kube_resourcequota{`+selector+`,type="used"})`),
	})
	return object{"pods": namespacePods(panels), "warnings": append(warnings, notes...), "resources": namespaceResources(resources)}
}

func namespacePods(panels map[string][]vmPoint) []object {
	rows := map[string]object{}
	key := func(p vmPoint) string { return p.Metric["namespace"] + "/" + p.Metric["pod"] }
	for _, p := range panels["phase"] {
		if p.Valid && p.Value == 1 && p.Metric["namespace"] != "" && p.Metric["pod"] != "" {
			rows[key(p)] = object{"namespace": p.Metric["namespace"], "pod": p.Metric["pod"], "phase": p.Metric["phase"]}
		}
	}
	for _, field := range []string{"qos", "containers", "cpuBound", "memoryBound", "ready", "reason", "cpu", "memory", "restarts", "cpuRequest", "memoryRequest", "cpuLimit", "memoryLimit", "info", "rx", "tx", "lastExit"} {
		for _, p := range panels[field] {
			row := rows[key(p)]
			if row == nil || !p.Valid {
				continue
			}
			if field == "qos" {
				row["qos"] = p.Metric["qos_class"]
				continue
			}
			if field == "info" {
				row["node"] = p.Metric["node"]
				row["ip"] = p.Metric["pod_ip"]
				continue
			}
			if field == "reason" || field == "lastExit" {
				row[field] = p.Metric["reason"]
				continue
			}
			if field != "restarts" && (row["phase"] == "Succeeded" || row["phase"] == "Failed") {
				continue
			}
			row[field] = p.Value
		}
	}
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]object, 0, len(keys))
	for _, k := range keys {
		out = append(out, rows[k])
	}
	return out
}

// Quota scopes may overlap. Keep rows separate even when resource names match.
func namespaceResources(panels map[string][]vmPoint) []object {
	rows := map[string]object{}
	for _, spec := range []struct {
		kind, label string
		fields      map[string]string
	}{
		{"Deployment", "deployment", map[string]string{"deployDesired": "desired", "deployReady": "ready"}},
		{"StatefulSet", "statefulset", map[string]string{"stsDesired": "desired", "stsReady": "ready"}},
		{"DaemonSet", "daemonset", map[string]string{"dsDesired": "desired", "dsReady": "ready"}},
		{"PVC", "persistentvolumeclaim", map[string]string{"pvcInfo": "storageclass", "pvcPhase": "phase", "pvcRequested": "requested", "pvcCapacity": "capacity", "pvcUsed": "used"}},
		{"ResourceQuota", "resourcequota", map[string]string{"quotaHard": "hard", "quotaUsed": "used"}},
	} {
		for panel, field := range spec.fields {
			for _, p := range panels[panel] {
				ns, name, res := p.Metric["namespace"], p.Metric[spec.label], p.Metric["resource"]
				if !p.Valid || ns == "" || name == "" {
					continue
				}
				key := ns + "/" + spec.kind + "/" + name + "/" + res
				if rows[key] == nil {
					rows[key] = object{"namespace": ns, "kind": spec.kind, "name": name, "resource": res}
				}
				if field == "phase" || field == "storageclass" {
					rows[key][field] = p.Metric[field]
				} else {
					rows[key][field] = p.Value
				}
			}
		}
	}
	keys := make([]string, 0, len(rows))
	for key := range rows {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]object, 0, len(rows))
	for _, key := range keys {
		out = append(out, rows[key])
	}
	return out
}

func podResourceQueries(selector string) []namedExpr {
	containers := `{job="cadvisor",` + selector + `,pod!="",container!="",container!="POD"}`
	return []namedExpr{
		panelExpr("phase", `max by(namespace,pod,phase)(kube_pod_status_phase{`+selector+`} == 1)`),
		panelExpr("info", `max by(namespace,pod,node,pod_ip)(kube_pod_info{`+selector+`})`),
		panelExpr("qos", `max by(namespace,pod,qos_class)(kube_pod_status_qos_class{`+selector+`} == 1)`),
		panelExpr("containers", `count by(namespace,pod)(kube_pod_container_info{`+selector+`})`),
		panelExpr("cpuBound", `count by(namespace,pod)(kube_pod_container_resource_limits{`+selector+`,resource="cpu"} > 0)`),
		panelExpr("memoryBound", `count by(namespace,pod)(kube_pod_container_resource_limits{`+selector+`,resource="memory"} > 0)`),
		panelExpr("cpuLimit", `sum by(namespace,pod)(kube_pod_container_resource_limits{`+selector+`,resource="cpu"})*1000`),
		panelExpr("memoryLimit", `sum by(namespace,pod)(kube_pod_container_resource_limits{`+selector+`,resource="memory"})/1048576`),
		panelExpr("lastExit", `max by(namespace,pod,reason)(kube_pod_container_status_last_terminated_reason{`+selector+`,reason=~"OOMKilled|Error"} == 1)`),
		panelExpr("ready", `max by(namespace,pod)(kube_pod_status_ready{`+selector+`,condition="true"})`),
		panelExpr("reason", `max by(namespace,pod,reason)(kube_pod_container_status_waiting_reason{`+selector+`} > 0)`),
		panelExpr("cpu", `sum by(namespace,pod)(rate(container_cpu_usage_seconds_total`+containers+`[2m]))*1000`),
		panelExpr("memory", `sum by(namespace,pod)(container_memory_working_set_bytes`+containers+`)/1048576`),
		panelExpr("restarts", `sum by(namespace,pod)(increase(kube_pod_container_status_restarts_total{`+selector+`}[1h]))`),
		panelExpr("cpuRequest", `sum by(namespace,pod)(kube_pod_container_resource_requests{`+selector+`,resource="cpu"})*1000`),
		panelExpr("memoryRequest", `sum by(namespace,pod)(kube_pod_container_resource_requests{`+selector+`,resource="memory"})/1048576`),
	}
}
