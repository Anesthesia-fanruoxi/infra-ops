package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

func (v connection) monitorReport(ctx context.Context) (object, error) {
	return v.streamReport(ctx, "", "", "", "")
}

func metricMenu(view string) bool {
	switch view {
	case "overview", "namespaces", "nodes", "workloads", "containers", "disk", "network", "topology", "pvc", "overcommit":
		return true
	}
	return false
}

func (v connection) streamReport(ctx context.Context, view, key, minutes, namespace string) (object, error) {
	proxy, source, err := v.vmSource(ctx)
	if err != nil {
		return nil, err
	}
	result := object{"source": source, "checked": time.Now().Unix()}
	result["view"] = view
	result["namespace"] = namespace
	if proxy == "" {
		if metricMenu(view) {
			result["metrics"] = object{"installed": false, "view": view}
		}
		return result, nil
	}
	if view == "" || view == "suite" || view == "targets" {
		v.readHealth(ctx, proxy, result)
	}
	if view == "" {
		dashboard, dashboardErr := v.dashboard(ctx, proxy)
		if dashboardErr != nil {
			result["dashboardError"] = dashboardErr.Error()
		} else {
			result["dashboard"] = dashboard
		}
	} else if metricMenu(view) {
		if cached, ok := cacheGet(key); ok {
			result["metrics"] = cached
		} else {
			queryCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
			metrics, e := v.monitorMetrics(queryCtx, proxy, view, map[string]string{"namespace": namespace})
			cancel()
			if e == nil {
				if m, ok := metrics.(object); ok {
					if warnings, ok := m["warnings"].([]string); ok && len(warnings) > 0 {
						for _, w := range warnings {
							if strings.Contains(w, "超时") {
								e = errors.New(w)
								break
							}
						}
					}
				}
			}
			if e != nil {
				result["metricsError"] = e.Error()
			} else {
				if m, ok := metrics.(object); ok {
					m["installed"] = true
					m["view"] = view
					m["source"] = source
				}
				result["metrics"] = metrics
				cacheSet(key, metrics)
			}
		}
		if (view == "overview" || view == "network") && minutes != "" {
			start, end, step, window, e := rangeWindow(minutes, "", "", time.Now())
			if e == nil {
				end -= end % step
				first := max(start, end-max(2*step, 90))
				first -= first % step
				trendCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
				delta, e := v.trends(trendCtx, proxy, first, end, step, window)
				cancel()
				if e == nil {
					result["delta"] = delta
				}
			}
		}
	}
	if view == "" || view == "alerts" {
		v.readAlertState(ctx, result, true)
	}
	return result, nil
}

func joinOr(parts []string) string {
	out := ""
	for i, part := range parts {
		if i > 0 {
			out += " or "
		}
		out += part
	}
	return out
}

// 证书剩余有效期来自套件内的 kubelet 证书探针（真实 TLS 握手读取证书有效期）。
func (v connection) certDiagnostics(ctx context.Context, proxy string) ([]object, error) {
	points, err := v.vmInstant(ctx, proxy, `max by(node)(kubelet_cert_expiry_timestamp_seconds)`)
	if err != nil {
		return nil, err
	}
	out := make([]object, 0, len(points))
	now := time.Now().Unix()
	for _, p := range points {
		if !p.Valid {
			continue
		}
		expiry := int64(p.Value)
		days := float64(expiry-now) / 86400
		out = append(out, object{
			"node": p.Metric["node"], "expiresAt": expiry, "daysLeft": days,
			"expired": expiry < now, "expiring": expiry >= now && days < 30,
		})
	}
	return out, nil
}

// Diagnostics are optional. Keep the report usable when the agent is unreachable.
func (v connection) attachScrapeErrors(ctx context.Context, rows []object) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	b, err := v.request(ctx, "/api/v1/namespaces/"+monitorNS+"/services/http:vmagent:8429/proxy/api/v1/targets?state=active", "")
	var resp struct {
		Data struct {
			ActiveTargets []struct {
				Labels    map[string]string
				LastError string
			}
		}
	}
	if err != nil || json.Unmarshal(b, &resp) != nil {
		return
	}
	failures := map[[2]string]string{}
	for _, t := range resp.Data.ActiveTargets {
		if t.LastError != "" {
			failures[[2]string{t.Labels["job"], t.Labels["instance"]}] = t.LastError
		}
	}
	for _, row := range rows {
		if row["ok"] == false {
			row["error"] = failures[[2]string{str(row["job"]), str(row["instance"])}]
		}
	}
}

func (h handler) monitorStream(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	ctx := c.Request.Context()
	view := c.Query("view")
	if !metricMenu(view) && view != "" && view != "alerts" && view != "targets" && view != "suite" && view != "rules" {
		c.AbortWithStatus(400)
		return
	}
	key := monitorCacheKey(c, "stream")
	minutes := ""
	for ctx.Err() == nil {
		taskID, _ := strconv.ParseInt(c.Param("id"), 10, 64)
		wake, unwatch := monitorInstallTasks.watch(taskID)
		v, err := h.load(c, c.Param("id"))
		var data object
		if err == nil {
			data, err = v.streamReport(ctx, view, key, minutes, c.Query("namespace"))
			minutes = c.Query("minutes")
		}
		if err != nil {
			data = object{"error": err.Error(), "view": view, "namespace": c.Query("namespace")}
		}
		if v.Server != "" && (view == "" || view == "suite" || view == "targets") {
			pods, e := v.request(ctx, "/api/v1/namespaces/"+monitorNS+"/pods?labelSelector=app.kubernetes.io%2Fpart-of%3Dinfra-ops-monitor", "")
			if e != nil {
				data["podError"] = e.Error()
			} else {
				var list struct {
					Items []struct {
						Metadata struct {
							Name   string
							Labels map[string]string
						}
						Spec   struct{ NodeName string }
						Status struct {
							Phase             string
							Conditions        []struct{ Type, Status, Message string }
							ContainerStatuses []struct {
								State struct {
									Waiting struct{ Reason, Message string }
								}
							}
						}
					}
				}
				if json.Unmarshal(pods, &list) == nil {
					rows := []object{}
					for _, p := range list.Items {
						ready := false
						reason := p.Status.Phase
						for _, cond := range p.Status.Conditions {
							if cond.Type == "Ready" {
								ready = cond.Status == "True"
							}
							if cond.Type == "PodScheduled" && cond.Status == "False" {
								reason = cond.Message
							}
						}
						for _, s := range p.Status.ContainerStatuses {
							if s.State.Waiting.Reason != "" {
								reason = s.State.Waiting.Reason + " " + s.State.Waiting.Message
							}
						}
						rows = append(rows, object{"name": p.Metadata.Name, "app": p.Metadata.Labels["app"], "node": p.Spec.NodeName, "ready": ready, "reason": reason})
					}
					data["pods"] = rows
				}
			}
		}
		if err == nil && v.Server != "" && (view == "" || view == "rules") {
			if id, parseErr := strconv.ParseInt(c.Param("id"), 10, 64); parseErr == nil {
				aiCtx, aiCancel := context.WithTimeout(ctx, 5*time.Second)
				if ai, ok := h.ruleAICompact(aiCtx, v, id); ok {
					data["ruleAI"] = ai
				}
				aiCancel()
			}
		}
		if taskID > 0 {
			data["installTask"] = monitorInstallTasks.view(taskID)
		}
		b, _ := json.Marshal(data)
		fmt.Fprintf(c.Writer, "event: report\ndata: %s\n\n", b)
		c.Writer.Flush()
		// Overview badges are supplemental. Never hold the page frame behind their I/O.
		if view == "overview" && err == nil && str(data["source"]) != "" && ctx.Err() == nil {
			badges := object{}
			if targets, e := v.instant(ctx, suiteVMQuery, "up"); e == nil {
				badges["targets"] = monitorTargets(targets)
			} else {
				badges["healthError"] = "采集目标查询失败：" + e.Error()
			}

			v.readAlertState(ctx, badges, false)
			payload, _ := json.Marshal(badges)
			fmt.Fprintf(c.Writer, "event: badges\ndata: %s\n\n", payload)
			c.Writer.Flush()
		}
		unwatch()
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-wake:
			timer.Stop()
		}
	}
}

func healthProbes() []string {
	var probes []string
	for _, metric := range []string{"up", "vmagent_remotewrite_bytes_sent_total", "kube_pod_info", "node_cpu_seconds_total", "container_cpu_usage_seconds_total", "container_memory_working_set_bytes"} {
		probes = append(probes, fmt.Sprintf(`label_replace(max(timestamp(%s)), "probe", "%s", "job", ".*")`, metric, metric))
	}
	for key, query := range map[string]string{
		"sent":     `sum(rate(vmagent_remotewrite_bytes_sent_total{job="vmagent"}[2m])) / 1024`,
		"pending":  `sum(vmagent_remotewrite_pending_data_bytes{job="vmagent"}) / 1048576`,
		"nodes":    `count(kube_node_info)`,
		"podCount": `count(kube_pod_info)`,
	} {
		probes = append(probes, fmt.Sprintf(`label_replace(%s, "probe", "%s", "job", ".*")`, query, key))
	}
	return probes
}

func (v connection) readHealth(ctx context.Context, proxy string, result object) {
	targets, err := v.instant(ctx, proxy, `up`)
	if err != nil {
		result["healthError"] = "采集目标查询失败：" + err.Error()
		return
	}
	rows := monitorTargets(targets)
	result["targets"] = rows
	// Track actual stored sample times, not the evaluation time of the query.
	probes := healthProbes()
	times, err := v.instant(ctx, proxy, joinOr(probes))
	if err != nil {
		result["healthError"] = err.Error()
	}
	stamps := map[string]int64{}
	for _, s := range times {
		switch key := s.Metric["probe"]; key {
		case "sent", "pending", "nodes", "podCount":
			result[key] = s.number()
			continue
		}
		if value, ok := s.value(); ok {
			stamps[s.Metric["probe"]] = int64(value)
		}
	}
	result["samples"] = stamps
	for _, row := range rows {
		if row["ok"] == false {
			v.attachScrapeErrors(ctx, rows)
			break
		}
	}
	if certs, err := v.certDiagnostics(ctx, proxy); err == nil {
		result["certificates"] = certs
	}

}
func (v connection) readAlertState(ctx context.Context, result object, includeSilences bool) {
	// Best-effort live alerts/silences for SSE-driven UI; failures must never blank the report.
	if alerts, err := v.activeAlerts(ctx, nil); err == nil {
		counts := object{"total": len(alerts), "critical": 0, "warning": 0, "info": 0, "silenced": 0}
		for _, a := range alerts {
			sev := str(a["severity"])
			if _, ok := counts[sev]; ok {
				counts[sev] = counts[sev].(int) + 1
			}
			if a["state"] == "silenced" {
				counts["silenced"] = counts["silenced"].(int) + 1
			}
		}
		result["activeAlerts"] = alerts
		result["alertCounts"] = counts
	} else {
		result["alertError"] = err.Error()
	}
	if includeSilences {
		if silences, err := v.listSilences(ctx); err == nil {
			result["silences"] = silences
		} else if result["alertError"] == nil {
			result["alertError"] = err.Error()
		}
	}

}

func monitorTargets(targets []vmSample) []object {
	rows := []object{}
	for _, s := range targets {
		rows = append(rows, object{"job": s.Metric["job"], "instance": s.Metric["instance"], "node": s.Metric["node"], "ok": s.number() == 1})
	}
	return rows
}
