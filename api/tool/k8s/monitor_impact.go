package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

func (v connection) installImpact(ctx context.Context, nodes []byte, count int) object {
	raw, e := v.request(ctx, "/api/v1/pods?fieldSelector=status.phase%21%3DSucceeded%2Cstatus.phase%21%3DFailed", "")
	var pods, ns, metrics struct{ Items []object }
	json.Unmarshal(nodes, &ns)
	reason := ""
	if e != nil || json.Unmarshal(raw, &pods) != nil || pods.Items == nil {
		reason = "未能读取完整的 Pod 列表"
	}
	mctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if b, err := v.request(mctx, "/apis/metrics.k8s.io/v1beta1/nodes", ""); err == nil {
		json.Unmarshal(b, &metrics)
	}
	usage := map[string]object{}
	for _, m := range metrics.Items {
		usage[str(obj(m["metadata"])["name"])] = obj(m["usage"])
	}
	type totals struct {
		cpu, mem float64
		exporter bool
	}
	byNode := map[string]totals{}
	existing := 0
	for _, p := range pods.Items {
		spec, meta := obj(p["spec"]), obj(p["metadata"])
		node := str(spec["nodeName"])
		cpu, mem := podResourceTotals(spec, "requests")
		val := byNode[node]
		val.cpu += cpu
		val.mem += mem
		labels := obj(meta["labels"])
		if meta["namespace"] == monitorNS && labels["app.kubernetes.io/part-of"] == "infra-ops-monitor" && meta["deletionTimestamp"] == nil {
			existing++
			if labels["app"] == "node-exporter" {
				val.exporter = true
			}
		}
		byNode[node] = val
	}
	pressure := monitorPressureReport(nodes, raw, reason, max(0, count-existing))
	warnings := pressure["warnings"].([]string)
	worst := 0.0
	sampled := 0
	risk := pressure["status"]
	for _, n := range ns.Items {
		meta, status := obj(n["metadata"]), obj(n["status"])
		if obj(meta["labels"])["kubernetes.io/os"] != "linux" || meta["deletionTimestamp"] != nil {
			continue
		}
		name := str(meta["name"])
		for _, c := range arr(status["conditions"]) {
			cond := obj(c)
			switch cond["type"] {
			case "MemoryPressure", "DiskPressure", "PIDPressure":
				if cond["status"] == "True" {
					warnings = append(warnings, name+" · "+str(cond["type"]))
					risk = "bad"
				}
			}
		}
		alloc := obj(status["allocatable"])
		cpu, mem := parseQuantityMilli(str(alloc["cpu"])), parseQuantityBytes(str(alloc["memory"]))
		if cpu <= 0 || mem <= 0 {
			warnings = append(warnings, name+" 缺少可分配容量")
			if risk != "bad" {
				risk = "unknown"
			}
			continue
		}
		val := byNode[name]
		if !val.exporter && (cpu-val.cpu < 50 || mem-val.mem < 64*1024*1024) {
			warnings = append(warnings, name+" 请求余量不足以放置节点采集器")
			risk = "bad"
		}
		if u := usage[name]; u["cpu"] != nil && u["memory"] != nil {
			sampled++
			pct := 100 * math.Max(parseQuantityMilli(str(u["cpu"]))/cpu, parseQuantityBytes(str(u["memory"]))/mem)
			worst = math.Max(worst, pct)
			if pct > 90 {
				warnings = append(warnings, fmt.Sprintf("%s 当前 CPU 或内存使用超过可分配量的 90%%", name))
				risk = "bad"
			} else if pct > 70 && risk == "ok" {
				risk = "warn"
			}
		}
	}
	pressure["warnings"] = warnings
	pressure["sampled"] = sampled
	pressure["peak"] = math.Round(worst*10) / 10
	pressure["impact"] = risk
	pressure["existing"] = existing
	return pressure
}

// Audit common namespace contents before allowing cascading namespace deletion.
func (v connection) removalImpact(ctx context.Context, names []string) (object, error) {
	known := map[string]bool{}
	for _, name := range names {
		known[name] = true
	}
	report := object{"pvcs": 0, "rbac": 0, "pods": 0, "cpu": 0.0, "memory": 0.0}
	for _, name := range names {
		if strings.HasPrefix(name, "ClusterRole") {
			report["rbac"] = report["rbac"].(int) + 1
		}
		if strings.HasPrefix(name, "PersistentVolumeClaim/") {
			report["pvcs"] = report["pvcs"].(int) + 1
		}
	}
	if report["rbac"].(int) > 0 {
		for _, resource := range []string{"clusterrolebindings", "rolebindings"} {
			raw, e := v.request(ctx, "/apis/rbac.authorization.k8s.io/v1/"+resource, "")
			if e != nil {
				return nil, fmt.Errorf("无法核查外部权限绑定，已停止卸载：%w", e)
			}
			var bindings struct {
				Items    []object
				Metadata object
			}
			if json.Unmarshal(raw, &bindings) != nil || bindings.Items == nil || str(bindings.Metadata["continue"]) != "" {
				return nil, errors.New("权限绑定列表不完整，已停止卸载")
			}
			for _, b := range bindings.Items {
				meta, ref := obj(b["metadata"]), obj(b["roleRef"])
				name := str(meta["name"])
				if resource == "clusterrolebindings" && known["ClusterRoleBinding/"+name] {
					continue
				}
				if ref["kind"] == "ClusterRole" && known["ClusterRole/"+str(ref["name"])] {
					return nil, fmt.Errorf("权限绑定 %s/%s 仍引用套件角色 %s，已阻止卸载", str(meta["namespace"]), name, ref["name"])
				}
			}
		}
	}
	if !known["Namespace/"+monitorNS] {
		return report, nil
	}
	owned := map[string]bool{}
	for _, path := range []string{
		"apps/v1/deployments", "apps/v1/daemonsets", "apps/v1/statefulsets", "apps/v1/replicasets",
		"batch/v1/jobs", "batch/v1/cronjobs", "networking.k8s.io/v1/ingresses",
		"v1/services", "v1/persistentvolumeclaims", "v1/configmaps", "v1/secrets", "v1/pods",
	} {
		i := strings.LastIndex(path, "/")
		prefix := "/apis/" + path[:i]
		if prefix == "/apis/v1" {
			prefix = "/api/v1"
		}
		raw, err := v.request(ctx, prefix+"/namespaces/"+monitorNS+path[i:], "")
		if err != nil {
			return nil, fmt.Errorf("卸载影响检查无法读取 %s，已停止：%w", path, err)
		}
		var list struct {
			Items    []object
			Metadata object
		}
		if json.Unmarshal(raw, &list) != nil || list.Items == nil || str(list.Metadata["continue"]) != "" {
			return nil, errors.New("卸载资源清单不完整：" + path)
		}
		for _, r := range list.Items {
			m := obj(r["metadata"])
			kind, name := str(r["kind"]), str(m["name"])
			if kind == "" {
				kind = map[string]string{"deployments": "Deployment", "daemonsets": "DaemonSet", "statefulsets": "StatefulSet", "replicasets": "ReplicaSet", "jobs": "Job", "cronjobs": "CronJob", "ingresses": "Ingress", "services": "Service", "persistentvolumeclaims": "PersistentVolumeClaim", "configmaps": "ConfigMap", "secrets": "Secret", "pods": "Pod"}[path[i+1:]]
			}
			key := kind + "/" + name
			if key == "ConfigMap/kube-root-ca.crt" {
				continue
			}
			managed := known[key]
			if kind == "ReplicaSet" || kind == "Pod" || kind == "Secret" {
				for _, ref := range arr(m["ownerReferences"]) {
					if owned[str(obj(ref)["uid"])] {
						managed = true
					}
				}
			}
			if kind == "Secret" && obj(m["labels"])["app.kubernetes.io/managed-by"] == "infra-ops" && obj(m["labels"])["app.kubernetes.io/part-of"] == "infra-ops-monitor" {
				managed = true
			}
			if !managed {
				return nil, fmt.Errorf("发现清单外资源 %s，删除命名空间会连带删除它，已阻止卸载", key)
			}
			if uid := str(m["uid"]); uid != "" {
				owned[uid] = true
			}
			if kind == "Pod" {
				cpu, mem := podResourceTotals(obj(r["spec"]), "requests")
				report["pods"] = report["pods"].(int) + 1
				report["cpu"] = report["cpu"].(float64) + cpu
				report["memory"] = report["memory"].(float64) + mem
			}
		}
	}
	return report, nil
}
