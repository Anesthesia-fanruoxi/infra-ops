package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

const suiteVMQuery = "/api/v1/namespaces/" + monitorNS + "/services/http:vmsingle:8428/proxy/api/v1/query_range"
const suiteVMPath = "/api/v1/namespaces/" + monitorNS + "/services/vmsingle"

// Only the managed suite can supply infra-ops history. Never scan unrelated namespaces.
func (v connection) vmSource(ctx context.Context) (string, string, error) {
	raw, err := v.monitorRequest(ctx, suiteVMPath, "监控服务发现")
	if errors.Is(err, apiStatus(404)) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("读取自有监控服务失败：%w", err)
	}
	var svc struct {
		Metadata struct {
			Name, Namespace     string
			Labels, Annotations map[string]string
		}
		Spec struct {
			Type     string
			Selector map[string]string
			Ports    []struct{ Port int }
		}
	}
	if json.Unmarshal(raw, &svc) != nil {
		return "", "", errors.New("无法解析自有监控服务")
	}
	m := svc.Metadata
	if m.Name != "vmsingle" || m.Namespace != monitorNS || m.Labels["app.kubernetes.io/managed-by"] != "infra-ops" || m.Annotations["infra-ops.io/manifest"] == "" || svc.Spec.Type == "ExternalName" || svc.Spec.Selector["app.kubernetes.io/part-of"] != "infra-ops-monitor" || svc.Spec.Selector["app"] != "vmsingle" {
		return "", "", errors.New("专用命名空间中存在非受管的同名服务，已停止接入，请检查资源归属")
	}
	for _, port := range svc.Spec.Ports {
		if port.Port == 8428 {
			return suiteVMQuery, monitorNS + "/vmsingle", nil
		}
	}
	return "", "", errors.New("自有监控服务缺少 8428 端口")
}

func (v connection) vmHistory(ctx context.Context, ns, pod, window, scope, incident string) (any, error) {
	minutes, _ := strconv.Atoi(window)
	if (scope != "cluster" && ((scope != "node" && !valid.MatchString(ns)) || !valid.MatchString(pod))) || (minutes != 15 && minutes != 60 && minutes != 360) {
		return nil, errors.New("监控查询范围无效")
	}
	proxy, source, err := v.vmSource(ctx)
	if err != nil {
		return nil, err
	}
	if proxy == "" {
		return map[string]bool{"found": false}, nil
	}
	end := time.Now().Unix()
	if incident != "" && scope == "pod" {
		ts, e := strconv.ParseInt(incident, 10, 64)
		if e != nil || ts <= 0 || ts > end {
			return nil, errors.New("异常时间无效")
		}
		end = min(end, ts+int64(minutes)*30)
	}
	step := int64(30)
	if minutes == 360 {
		step = 120
	}
	selector := fmt.Sprintf(`{namespace=%q,pod=%q,container!="",container!="POD"}`, ns, pod)
	result := map[string]any{"found": true, "source": source, "end": end, "step": step}
	queries := map[string]string{
		"cpu":    "max by(container)(rate(container_cpu_usage_seconds_total" + selector + "[2m])) * 1000",
		"memory": "max by(container)(container_memory_working_set_bytes" + selector + ") / 1048576",
	}
	if scope == "cluster" {
		queries = map[string]string{
			"cpu":    `100 * (1 - avg(rate(node_cpu_seconds_total{job="node-exporter",mode="idle"}[2m])))`,
			"memory": `100 * (1 - sum(node_memory_MemAvailable_bytes{job="node-exporter"}) / sum(node_memory_MemTotal_bytes{job="node-exporter"}))`,
		}
	} else if scope == "node" {
		queries = map[string]string{
			"cpu":    fmt.Sprintf(`100 * (1 - avg(rate(node_cpu_seconds_total{node=%q,mode="idle"}[2m])))`, pod),
			"memory": fmt.Sprintf(`(max(node_memory_MemTotal_bytes{node=%q}) - max(node_memory_MemAvailable_bytes{node=%q})) / 1048576`, pod, pod),
		}
	}
	for key, expr := range queries {
		q := url.Values{"query": {expr}, "start": {strconv.FormatInt(end-int64(minutes)*60, 10)}, "end": {strconv.FormatInt(end, 10)}, "step": {strconv.FormatInt(step, 10)}}
		b, e := v.monitorRequest(ctx, proxy+"?"+q.Encode(), "资源历史")
		if e != nil {
			return nil, fmt.Errorf("%s 查询失败，请检查 services/proxy 权限和服务状态：%w", source, e)
		}
		var reply struct {
			Status string
			Data   struct {
				Result []struct {
					Metric struct {
						Container string `json:"container"`
					} `json:"metric"`
					Values [][]any `json:"values"`
				}
			}
		}
		if json.Unmarshal(b, &reply) != nil || reply.Status != "success" || reply.Data.Result == nil {
			return nil, fmt.Errorf("%s 未返回有效时序数据", source)
		}
		result[key] = reply.Data.Result
	}
	return result, nil
}
