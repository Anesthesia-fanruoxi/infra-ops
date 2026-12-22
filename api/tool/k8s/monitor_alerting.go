package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	alertmanagerBase = "/api/v1/namespaces/" + monitorNS + "/services/http:alertmanager:9093/proxy"
	amAlertsPath     = alertmanagerBase + "/api/v2/alerts"
	amSilencesPath   = alertmanagerBase + "/api/v2/silences"
	amSilencePath    = alertmanagerBase + "/api/v2/silence/"
)

// requestMethod 用于需要 POST/DELETE 且要读取响应的上游请求。
func (v connection) requestMethod(ctx context.Context, method, path, body string) ([]byte, error) {
	stream, err := v.openMethod(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	const max = 4 << 20
	data, err := io.ReadAll(io.LimitReader(stream, max+1))
	if len(data) > max {
		return nil, errors.New("上游响应超过 4 MB")
	}
	return data, err
}

type amAlert struct {
	Annotations map[string]string `json:"annotations"`
	EndsAt      string            `json:"endsAt"`
	Fingerprint string            `json:"fingerprint"`
	Receivers   []struct {
		Name string `json:"name"`
	} `json:"receivers"`
	StartsAt string `json:"startsAt"`
	Status   struct {
		InhibitedBy []string `json:"inhibitedBy"`
		SilencedBy  []string `json:"silencedBy"`
		State       string   `json:"state"`
	} `json:"status"`
	UpdatedAt string            `json:"updatedAt"`
	Labels    map[string]string `json:"labels"`
}

func parseAnyTime(text string) (time.Time, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, text); err == nil {
		return t, true
	}
	if n, err := strconv.ParseFloat(text, 64); err == nil {
		if n > 1e12 {
			return time.UnixMilli(int64(n)), true
		}
		return time.Unix(int64(n), 0), true
	}
	return time.Time{}, false
}

func severityRank(severity string) int {
	switch severity {
	case "critical":
		return 3
	case "warning":
		return 2
	case "info":
		return 1
	default:
		return 0
	}
}

func (v connection) activeAlerts(ctx context.Context, rules []alertRule) ([]object, error) {
	raw, err := v.request(ctx, amAlertsPath+"?active=true&silenced=true&inhibited=true", "")
	if err != nil {
		return nil, fmt.Errorf("读取当前告警失败：%w", err)
	}
	var alerts []amAlert
	if json.Unmarshal(raw, &alerts) != nil {
		return nil, errors.New("Alertmanager 返回的告警格式无效")
	}
	ruleMap := map[string]alertRule{}
	for _, rule := range rules {
		ruleMap[rule.ID] = rule
	}
	out := make([]object, 0, len(alerts))
	for _, a := range alerts {
		labels := a.Labels
		if labels == nil {
			labels = map[string]string{}
		}
		annotations := a.Annotations
		if annotations == nil {
			annotations = map[string]string{}
		}
		ruleID := labels["rule_id"]
		ruleName := labels["rule_name"]
		threshold := annotations["threshold"]
		unit := ""
		if rule, ok := ruleMap[ruleID]; ok {
			if ruleName == "" {
				ruleName = rule.Name
			}
			if threshold == "" {
				threshold = ruleThresholdText(rule)
			}
			unit = rule.Unit
		}
		if ruleName == "" {
			ruleName = labels["alertname"]
		}
		severity := labels["severity"]
		if severity == "" {
			severity = "warning"
		}
		state := a.Status.State
		if len(a.Status.SilencedBy) > 0 {
			state = "silenced"
		} else if len(a.Status.InhibitedBy) > 0 {
			state = "inhibited"
		}
		startedAt := a.StartsAt
		startTime, hasStart := parseAnyTime(a.StartsAt)
		durationSeconds := int64(0)
		if hasStart {
			durationSeconds = int64(time.Since(startTime).Seconds())
			if durationSeconds < 0 {
				durationSeconds = 0
			}
		}
		out = append(out, object{
			"fingerprint":  a.Fingerprint,
			"ruleId":       ruleID,
			"ruleName":     ruleName,
			"alertname":    labels["alertname"],
			"name":         ruleName,
			"severity":     severity,
			"state":        state,
			"status":       a.Status.State,
			"silenced":     len(a.Status.SilencedBy) > 0,
			"silencedBy":   a.Status.SilencedBy,
			"inhibitedBy":  a.Status.InhibitedBy,
			"startsAt":     startedAt,
			"endsAt":       a.EndsAt,
			"updatedAt":    a.UpdatedAt,
			"durationSec":  durationSeconds,
			"labels":       labels,
			"annotations":  annotations,
			"object":       previewObjectName(labels),
			"currentValue": annotations["value"],
			"threshold":    threshold,
			"unit":         unit,
			"summary":      annotations["summary"],
			"description":  annotations["description"],
			"target":       annotations["target"],
			"source":       "alertmanager",
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		si, sj := severityRank(str(out[i]["severity"])), severityRank(str(out[j]["severity"]))
		if si != sj {
			return si > sj
		}
		return fmt.Sprint(out[i]["startsAt"]) > fmt.Sprint(out[j]["startsAt"])
	})
	return out, nil
}

type adapterHistoryItem struct {
	Time        string            `json:"time"`
	Status      string            `json:"status"`
	Fingerprint string            `json:"fingerprint"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    string            `json:"startsAt"`
	EndsAt      string            `json:"endsAt"`
	RuleID      string            `json:"ruleId"`
	Value       string            `json:"value"`
	Threshold   string            `json:"threshold"`
	Object      string            `json:"object"`
}

type notificationMember struct {
	Fingerprint string `json:"fingerprint"`
	StartsAt    string `json:"startsAt"`
	Object      string `json:"object"`
	Value       string `json:"value"`
}

type adapterNotification struct {
	EventStatus string               `json:"eventStatus,omitempty"`
	Members     []notificationMember `json:"members,omitempty"`
	Time        string               `json:"time"`
	ChannelID   string               `json:"channelId"`
	ChannelName string               `json:"channelName"`
	ChannelType string               `json:"channelType"`
	MessageType string               `json:"messageType,omitempty"`
	Status      string               `json:"status"`
	Error       string               `json:"error"`
	Title       string               `json:"title"`
	Fingerprint string               `json:"fingerprint"`
	StartsAt    string               `json:"startsAt"`
	RuleName    string               `json:"ruleName"`
	Severity    string               `json:"severity"`
	Object      string               `json:"object"`
}

func (v connection) adapterHistory(ctx context.Context, limit int) ([]adapterHistoryItem, bool, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	raw, err := v.request(ctx, notifyAdapterBase+"/history?limit="+strconv.Itoa(limit), "")
	if err != nil {
		return nil, false, err
	}
	var reply struct {
		Items []adapterHistoryItem `json:"items"`
	}
	if json.Unmarshal(raw, &reply) != nil {
		return nil, true, errors.New("通知适配器返回的历史告警格式无效")
	}
	return reply.Items, true, nil
}

func (v connection) adapterNotifications(ctx context.Context, limit int) ([]adapterNotification, int, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	raw, err := v.request(ctx, notifyAdapterBase+"/notifications?limit="+strconv.Itoa(limit), "")
	if err != nil {
		return nil, 0, err
	}
	var reply struct {
		FeishuCardVersion int                   `json:"feishuCardVersion"`
		Items             []adapterNotification `json:"items"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.FeishuCardVersion < 0 || (reply.FeishuCardVersion == 0 && reply.Items == nil) {
		return nil, 0, errors.New("通知适配器返回的发送记录格式无效")
	}
	return reply.Items, reply.FeishuCardVersion, nil
}

func (v connection) historyAlerts(ctx context.Context, limit int) (object, error) {
	events, available, err := v.adapterHistory(ctx, limit)
	if err != nil {
		return object{
			"available": false,
			"items":     []object{},
			"note":      "未检测到通知适配器或历史记录不可读，告警历史依赖套件内的 notify-adapter（请升级监控套件）。",
			"error":     err.Error(),
		}, nil
	}
	notifications, _, _ := v.adapterNotifications(ctx, limit)
	type record struct {
		key         string
		fingerprint string
		startsAt    string
		labels      map[string]string
		annotations map[string]string
		firstSeen   time.Time
		lastSeen    time.Time
		resolvedAt  time.Time
		status      string
		count       int
		ruleID      string
		value       string
		threshold   string
		object      string
	}
	records := map[string]*record{}
	for _, ev := range events {
		if ev.Fingerprint == "" {
			continue
		}
		key := ev.Fingerprint + "|" + ev.StartsAt
		if ev.StartsAt == "" {
			key = ev.Fingerprint
		}
		rec, ok := records[key]
		if !ok {
			rec = &record{key: key, fingerprint: ev.Fingerprint, startsAt: ev.StartsAt, labels: ev.Labels, annotations: ev.Annotations, status: "firing"}
			records[key] = rec
		}
		if len(ev.Labels) > 0 && len(rec.labels) == 0 {
			rec.labels = ev.Labels
		}
		if len(ev.Annotations) > 0 && len(rec.annotations) == 0 {
			rec.annotations = ev.Annotations
		}
		if ev.RuleID != "" {
			rec.ruleID = ev.RuleID
		}
		if ev.Value != "" {
			rec.value = ev.Value
		}
		if ev.Threshold != "" {
			rec.threshold = ev.Threshold
		}
		if ev.Object != "" {
			rec.object = ev.Object
		}
		t, okTime := parseAnyTime(ev.Time)
		if okTime {
			if rec.firstSeen.IsZero() || t.Before(rec.firstSeen) {
				rec.firstSeen = t
			}
			if t.After(rec.lastSeen) {
				rec.lastSeen = t
			}
			if ev.Status == "resolved" && t.After(rec.resolvedAt) {
				rec.resolvedAt = t
			}
		}
		if ev.Status == "resolved" {
			rec.status = "resolved"
			if ev.EndsAt != "" {
				rec.startsAt = ev.StartsAt
			}
		} else if ev.Status == "firing" && rec.status != "resolved" {
			rec.status = "firing"
		}
		rec.count++
	}
	notifByKey := map[string][]object{}
	for _, n := range notifications {
		item := object{
			"time": n.Time, "channelId": n.ChannelID, "channelName": n.ChannelName, "channelType": n.ChannelType,
			"status": n.Status, "error": n.Error, "title": n.Title, "messageType": n.MessageType,
		}
		members := n.Members
		if len(members) == 0 {
			members = []notificationMember{{Fingerprint: n.Fingerprint, StartsAt: n.StartsAt}}
		}
		for _, member := range members {
			key := member.Fingerprint
			if member.StartsAt != "" {
				key += "|" + member.StartsAt
			}
			notifByKey[key] = append(notifByKey[key], item)
		}
	}
	out := make([]object, 0, len(records))
	for _, rec := range records {
		labels := rec.labels
		if labels == nil {
			labels = map[string]string{}
		}
		annotations := rec.annotations
		if annotations == nil {
			annotations = map[string]string{}
		}
		ruleName := labels["rule_name"]
		if ruleName == "" {
			ruleName = labels["alertname"]
		}
		ruleID := rec.ruleID
		if ruleID == "" {
			ruleID = labels["rule_id"]
		}
		objectName := rec.object
		if objectName == "" {
			objectName = previewObjectName(labels)
		}
		value := rec.value
		if value == "" {
			value = annotations["value"]
		}
		threshold := rec.threshold
		if threshold == "" {
			threshold = annotations["threshold"]
		}
		endedAt := ""
		if !rec.resolvedAt.IsZero() {
			endedAt = rec.resolvedAt.UTC().Format(time.RFC3339)
		}
		notes := notifByKey[rec.key]
		if len(notes) == 0 {
			// 兼容适配器未写 StartsAt 的通知记录
			for k, list := range notifByKey {
				if strings.HasPrefix(k, rec.fingerprint+"|") {
					notes = append(notes, list...)
				}
			}
		}
		failed := 0
		for _, n := range notes {
			if str(n["status"]) == "failed" {
				failed++
			}
		}
		out = append(out, object{
			"fingerprint": rec.fingerprint,
			"ruleId":      ruleID,
			"ruleName":    ruleName,
			"alertname":   labels["alertname"],
			"name":        ruleName,
			"severity":    labels["severity"],
			"state":       rec.status,
			"status":      rec.status,
			"startsAt":    rec.startsAt,
			"firstSeen":   rec.firstSeen.UTC().Format(time.RFC3339),
			"lastSeen":    rec.lastSeen.UTC().Format(time.RFC3339),
			"resolvedAt":  endedAt,
			"durationSec": func() int64 {
				end := rec.lastSeen
				if !rec.resolvedAt.IsZero() {
					end = rec.resolvedAt
				}
				if rec.firstSeen.IsZero() || end.Before(rec.firstSeen) {
					return 0
				}
				return int64(end.Sub(rec.firstSeen).Seconds())
			}(),
			"labels":        labels,
			"annotations":   annotations,
			"object":        objectName,
			"currentValue":  value,
			"threshold":     threshold,
			"summary":       annotations["summary"],
			"description":   annotations["description"],
			"target":        annotations["target"],
			"notifications": notes,
			"notifyCount":   len(notes),
			"notifyFailed":  failed,
			"repeatCount":   rec.count,
			"source":        "adapter",
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return fmt.Sprint(out[i]["lastSeen"]) > fmt.Sprint(out[j]["lastSeen"])
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return object{"available": available, "items": out, "checked": time.Now().Unix()}, nil
}

// ---------- 静默 ----------

type silenceMatcher struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	IsRegex bool   `json:"isRegex"`
	IsEqual bool   `json:"isEqual"`
}

type silenceRequest struct {
	Matchers        []silenceMatcher `json:"matchers"`
	DurationMinutes int              `json:"durationMinutes"`
	Comment         string           `json:"comment"`
}

type amSilence struct {
	ID     string `json:"id"`
	Status struct {
		State string `json:"state"`
	} `json:"status"`
	UpdatedAt string           `json:"updatedAt"`
	StartsAt  string           `json:"startsAt"`
	EndsAt    string           `json:"endsAt"`
	CreatedBy string           `json:"createdBy"`
	Comment   string           `json:"comment"`
	Matchers  []silenceMatcher `json:"matchers"`
}

var labelNamePattern = func(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i, r := range s {
		if i == 0 && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_') {
			return false
		}
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

func (v connection) listSilences(ctx context.Context) ([]object, error) {
	raw, err := v.request(ctx, amSilencesPath, "")
	if err != nil {
		return nil, fmt.Errorf("读取静默规则失败：%w", err)
	}
	var list []amSilence
	if json.Unmarshal(raw, &list) != nil {
		return nil, errors.New("Alertmanager 返回的静默规则格式无效")
	}
	out := make([]object, 0, len(list))
	for _, item := range list {
		out = append(out, object{
			"id": item.ID, "state": item.Status.State, "startsAt": item.StartsAt, "endsAt": item.EndsAt,
			"updatedAt": item.UpdatedAt, "createdBy": item.CreatedBy, "comment": item.Comment, "matchers": item.Matchers,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return fmt.Sprint(out[i]["startsAt"]) > fmt.Sprint(out[j]["startsAt"]) })
	return out, nil
}

func (v connection) createSilence(ctx context.Context, in silenceRequest) (object, error) {
	if len(in.Matchers) == 0 || len(in.Matchers) > 20 {
		return nil, errors.New("请提供需要静默的告警标签匹配条件")
	}
	for i := range in.Matchers {
		m := &in.Matchers[i]
		m.Name = strings.TrimSpace(m.Name)
		if !labelNamePattern(m.Name) {
			return nil, errors.New("静默标签名称无效：" + m.Name)
		}
		if len(m.Value) > 1024 {
			return nil, errors.New("静默标签值过长")
		}
		if m.Value == "" {
			return nil, errors.New("静默标签值不能为空")
		}
	}
	if in.DurationMinutes < 1 || in.DurationMinutes > 30*24*60 {
		return nil, errors.New("静默时长必须在 1 分钟到 30 天之间")
	}
	in.Comment = strings.TrimSpace(in.Comment)
	if len(in.Comment) > 200 {
		return nil, errors.New("静默备注不能超过 200 个字符")
	}
	if in.Comment == "" {
		in.Comment = "infra-ops 控制台静默"
	}
	now := time.Now().UTC()
	body := object{
		"matchers":  in.Matchers,
		"startsAt":  now.Format(time.RFC3339),
		"endsAt":    now.Add(time.Duration(in.DurationMinutes) * time.Minute).Format(time.RFC3339),
		"createdBy": "infra-ops",
		"comment":   in.Comment,
	}
	raw, err := v.requestMethod(ctx, "POST", amSilencesPath, mustJSON(body))
	if err != nil {
		return nil, fmt.Errorf("创建静默失败：%w", err)
	}
	var reply struct {
		SilenceID string `json:"silenceID"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.SilenceID == "" {
		return nil, errors.New("Alertmanager 未返回静默 ID")
	}
	return object{
		"silenceID": reply.SilenceID,
		"startsAt":  body["startsAt"],
		"endsAt":    body["endsAt"],
		"comment":   in.Comment,
	}, nil
}

func (v connection) deleteSilence(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if len(id) == 0 || len(id) > 80 {
		return errors.New("静默 ID 无效")
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return errors.New("静默 ID 无效")
		}
	}
	if _, err := v.requestMethod(ctx, "DELETE", amSilencePath+id, ""); err != nil {
		return fmt.Errorf("解除静默失败：%w", err)
	}
	return nil
}

func (v connection) alertsOverview(ctx context.Context, view string, limit int) (object, error) {
	result := object{"checked": time.Now().Unix(), "warnings": []string{}}
	warnings := []string{}
	includeActive := view == "" || view == "all" || view == "active"
	includeHistory := view == "" || view == "all" || view == "history"
	if includeActive {
		rules, _, ruleErr := v.loadRules(ctx)
		if ruleErr != nil {
			warnings = append(warnings, ruleErr.Error())
		}
		active, err := v.activeAlerts(ctx, rules)
		if err != nil {
			warnings = append(warnings, err.Error())
			result["active"] = []object{}
			result["activeError"] = err.Error()
		} else {
			result["active"] = active
			counts := map[string]int{"total": len(active), "critical": 0, "warning": 0, "info": 0, "silenced": 0}
			for _, a := range active {
				sev := str(a["severity"])
				if _, ok := counts[sev]; ok {
					counts[sev]++
				}
				if str(a["state"]) == "silenced" {
					counts["silenced"]++
				}
			}
			result["counts"] = counts
		}
		silences, err := v.listSilences(ctx)
		if err != nil {
			warnings = append(warnings, err.Error())
			result["silences"] = []object{}
		} else {
			result["silences"] = silences
		}
	}
	if includeHistory {
		history, err := v.historyAlerts(ctx, limit)
		if err != nil {
			warnings = append(warnings, "告警历史读取失败："+err.Error())
			result["history"] = object{"available": false, "items": []object{}}
		} else {
			result["history"] = history
		}
		records, _, notifyErr := v.adapterNotifications(ctx, limit)
		if notifyErr == nil {
			items := make([]object, 0, len(records))
			for _, n := range records {
				items = append(items, object{
					"time": n.Time, "channelId": n.ChannelID, "channelName": n.ChannelName, "channelType": n.ChannelType,
					"status": n.Status, "error": n.Error, "title": n.Title, "fingerprint": n.Fingerprint, "messageType": n.MessageType,
					"startsAt": n.StartsAt, "ruleName": n.RuleName, "severity": n.Severity, "object": n.Object,
				})
			}
			sort.SliceStable(items, func(i, j int) bool { return fmt.Sprint(items[i]["time"]) > fmt.Sprint(items[j]["time"]) })
			if len(items) > limit {
				items = items[:limit]
			}
			result["notifications"] = items
		} else {
			result["notifications"] = []object{}
		}
	}
	result["warnings"] = warnings
	return result, nil
}
