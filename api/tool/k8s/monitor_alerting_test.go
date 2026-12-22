package k8s

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAlertingOverviewSilencesAndHistory(t *testing.T) {
	now := time.Now().UTC()
	startsAt := now.Add(-2 * time.Minute).Format(time.RFC3339)
	alertsRaw, _ := json.Marshal([]object{
		object{
			"fingerprint": "fp-critical", "startsAt": startsAt, "endsAt": now.Add(time.Hour).Format(time.RFC3339),
			"labels":      object{"alertname": "NodeCPUHigh", "severity": "critical", "rule_id": "nodecpu", "rule_name": "节点 CPU 使用率过高", "node": "n1"},
			"annotations": object{"value": "97.5", "threshold": "> 85%", "summary": "节点 CPU 使用率过高 · n1", "description": "CPU 持续偏高", "target": "node"},
			"status":      object{"state": "active", "silencedBy": []string{}, "inhibitedBy": []string{}},
		},
		object{
			"fingerprint": "fp-silenced", "startsAt": startsAt,
			"labels":      object{"alertname": "PodFailed", "severity": "warning", "rule_name": "Pod Failed", "namespace": "prod", "pod": "web-1"},
			"annotations": object{"value": "1", "threshold": "> 0"},
			"status":      object{"state": "active", "silencedBy": []string{"sil-1"}, "inhibitedBy": []string{}},
		},
		object{
			"fingerprint": "fp-inhibited", "startsAt": startsAt,
			"labels":      object{"alertname": "InfoAlert", "severity": "info", "rule_name": "提示告警", "job": "vmagent", "instance": "10.0.0.1:8429"},
			"annotations": object{"value": "3"},
			"status":      object{"state": "active", "silencedBy": []string{}, "inhibitedBy": []string{"inhibit-1"}},
		},
	})
	silencesRaw := `[{"id":"sil-1","status":{"state":"active"},"updatedAt":"2026-12-18T00:00:00Z","startsAt":"2026-12-18T00:00:00Z","endsAt":"2026-12-18T02:00:00Z","createdBy":"infra-ops","comment":"维护窗口","matchers":[{"name":"alertname","value":"PodFailed","isRegex":false,"isEqual":true}]}]`
	first := now.Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	second := now.Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	resolved := now.Add(-1 * time.Minute).UTC().Format(time.RFC3339)
	historyRaw, _ := json.Marshal(object{"items": []object{
		object{"time": first, "status": "firing", "fingerprint": "fp-critical", "startsAt": startsAt, "labels": object{"rule_name": "节点 CPU 使用率过高", "severity": "critical", "node": "n1"}, "annotations": object{"value": "95", "threshold": "> 85%"}, "ruleId": "nodecpu", "value": "95", "threshold": "> 85%", "object": "n1"},
		object{"time": second, "status": "firing", "fingerprint": "fp-critical", "startsAt": startsAt, "labels": object{"rule_name": "节点 CPU 使用率过高", "severity": "critical", "node": "n1"}, "annotations": object{"value": "96", "threshold": "> 85%"}, "ruleId": "nodecpu", "value": "96", "threshold": "> 85%"},
		object{"time": resolved, "status": "resolved", "fingerprint": "fp-critical", "startsAt": startsAt, "endsAt": resolved, "labels": object{"rule_name": "节点 CPU 使用率过高", "severity": "critical", "node": "n1"}, "annotations": object{"value": "80", "threshold": "> 85%"}, "ruleId": "nodecpu", "value": "80"},
	}})
	notifyRaw, _ := json.Marshal(object{"items": []object{
		object{"time": first, "channelId": "c1", "channelName": "值班群", "channelType": "dingtalk", "status": "success", "error": "", "title": "【严重告警】节点 CPU", "fingerprint": "fp-other", "startsAt": startsAt, "members": []object{{"fingerprint": "fp-other", "startsAt": startsAt}, {"fingerprint": "fp-critical", "startsAt": startsAt}}, "ruleName": "节点 CPU 使用率过高", "severity": "critical", "object": "n1"},
		object{"time": second, "channelId": "c2", "channelName": "邮件", "channelType": "email", "status": "failed", "error": "SMTP 认证失败", "title": "【严重告警】节点 CPU", "fingerprint": "fp-critical", "startsAt": startsAt, "ruleName": "节点 CPU 使用率过高", "severity": "critical", "object": "n1"},
	}})

	var mu sync.Mutex
	var silenceBody object
	var deleteMethods []string
	broken := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == rulesConfigMapPath && r.Method == "GET":
			http.NotFound(w, r)
		case strings.HasSuffix(r.URL.Path, "/proxy/api/v2/alerts") && r.Method == "GET":
			if broken {
				fmt.Fprint(w, `{"error":"upstream unavailable"}`)
				return
			}
			w.Write(alertsRaw)
		case strings.HasSuffix(r.URL.Path, "/proxy/api/v2/silences") && r.Method == "GET":
			if broken {
				w.WriteHeader(500)
				return
			}
			fmt.Fprint(w, silencesRaw)
		case strings.HasSuffix(r.URL.Path, "/proxy/api/v2/silences") && r.Method == "POST":
			b, _ := io.ReadAll(r.Body)
			if json.Unmarshal(b, &silenceBody) != nil {
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, `{"silenceID":"sil-1"}`)
		case strings.HasPrefix(r.URL.Path, amSilencePath) && r.Method == "DELETE":
			deleteMethods = append(deleteMethods, r.Method)
			w.WriteHeader(200)
		case strings.HasSuffix(r.URL.Path, "/proxy/history"):
			if broken {
				w.WriteHeader(500)
				return
			}
			w.Write(historyRaw)
		case strings.HasSuffix(r.URL.Path, "/proxy/notifications"):
			w.Write(notifyRaw)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	v := connection{Server: server.URL, Token: "t", CA: ca}
	ctx := context.Background()

	overview, err := v.alertsOverview(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	active := overview["active"].([]object)
	if len(active) != 3 {
		t.Fatalf("活跃告警数量：%d", len(active))
	}
	byFP := map[string]object{}
	for _, a := range active {
		byFP[str(a["fingerprint"])] = a
	}
	crit := byFP["fp-critical"]
	if crit["ruleName"] != "节点 CPU 使用率过高" || crit["severity"] != "critical" || crit["state"] != "active" || crit["object"] != "n1" || crit["currentValue"] != "97.5" || crit["threshold"] != "> 85%" {
		t.Fatalf("活跃告警映射错误：%+v", crit)
	}
	if d := crit["durationSec"].(int64); d < 110 || d > 180 {
		t.Fatalf("告警持续时间计算异常：%d", d)
	}
	if byFP["fp-silenced"]["state"] != "silenced" || byFP["fp-silenced"]["object"] != "prod/web-1" || byFP["fp-silenced"]["silenced"] != true {
		t.Fatalf("静默告警映射错误：%+v", byFP["fp-silenced"])
	}
	if byFP["fp-inhibited"]["state"] != "inhibited" || byFP["fp-inhibited"]["object"] != "vmagent / 10.0.0.1:8429" {
		t.Fatalf("抑制告警映射错误：%+v", byFP["fp-inhibited"])
	}
	counts := overview["counts"].(map[string]int)
	if counts["total"] != 3 || counts["critical"] != 1 || counts["warning"] != 1 || counts["info"] != 1 || counts["silenced"] != 1 {
		t.Fatalf("告警计数错误：%+v", counts)
	}
	silences := overview["silences"].([]object)
	if len(silences) != 1 || silences[0]["id"] != "sil-1" || silences[0]["comment"] != "维护窗口" || len(silences[0]["matchers"].([]silenceMatcher)) != 1 {
		t.Fatalf("静默列表映射错误：%+v", silences)
	}
	history := overview["history"].(object)
	if history["available"] != true {
		t.Fatalf("历史告警应可用：%+v", history)
	}
	items := history["items"].([]object)
	if len(items) != 1 {
		t.Fatalf("历史折合为 1 条记录，实际 %d：%+v", len(items), items)
	}
	item := items[0]
	if item["state"] != "resolved" || item["resolvedAt"] == "" || item["notifyCount"] != 2 || item["notifyFailed"] != 1 || item["currentValue"] != "80" {
		t.Fatalf("历史聚合错误：%+v", item)
	}
	if d := item["durationSec"].(int64); d < 500 || d > 560 {
		t.Fatalf("历史持续时间错误：%d", d)
	}
	if notes := item["notifications"].([]object); len(notes) != 2 || notes[1]["status"] != "failed" {
		t.Fatalf("历史通知记录关联错误：%+v", notes)
	}
	if len(overview["warnings"].([]string)) != 0 {
		t.Fatalf("正常读取不应有 warnings：%v", overview["warnings"])
	}
	if raw, _ := json.Marshal(overview); strings.Contains(string(raw), "webhook") || strings.Contains(string(raw), "password") {
		t.Fatal("告警响应不应包含凭据字段")
	}

	// 仅 active / 仅 history 视图
	onlyActive, err := v.alertsOverview(ctx, "active", 10)
	if err != nil || onlyActive["active"] == nil || onlyActive["history"] != nil {
		t.Fatalf("active 视图范围错误：%+v %v", onlyActive, err)
	}
	onlyHistory, err := v.alertsOverview(ctx, "history", 10)
	if err != nil || onlyHistory["active"] != nil || onlyHistory["history"] == nil {
		t.Fatalf("history 视图范围错误：%+v %v", onlyHistory, err)
	}

	// Alertmanager 失败时页面结构仍完整并给出可读诊断
	broken = true
	degraded, err := v.alertsOverview(ctx, "", 10)
	if err != nil {
		t.Fatal("上游失败不应让接口整体报错", err)
	}
	if len(degraded["active"].([]object)) != 0 || degraded["activeError"] == nil || len(degraded["warnings"].([]string)) == 0 {
		t.Fatalf("降级响应缺少诊断：%+v", degraded)
	}
	if h := degraded["history"].(object); h["available"] != false {
		t.Fatalf("历史不可用应明确标注：%+v", h)
	}
	broken = false

	// 静默参数校验与创建/解除
	invalidSilences := []silenceRequest{
		{DurationMinutes: 30},
		{Matchers: []silenceMatcher{{Name: "bad-name", Value: "x"}}, DurationMinutes: 30},
		{Matchers: []silenceMatcher{{Name: "node", Value: ""}}, DurationMinutes: 30},
		{Matchers: []silenceMatcher{{Name: "node", Value: "n1"}}, DurationMinutes: 0},
		{Matchers: []silenceMatcher{{Name: "node", Value: "n1"}}, DurationMinutes: 31 * 24 * 60},
		{Matchers: []silenceMatcher{{Name: "node", Value: "n1"}}, DurationMinutes: 30, Comment: strings.Repeat("字", 201)},
	}
	for i, in := range invalidSilences {
		if _, err := v.createSilence(ctx, in); err == nil {
			t.Fatalf("非法静默 #%d 应被拒绝：%+v", i, in)
		}
	}
	created, err := v.createSilence(ctx, silenceRequest{
		Matchers:        []silenceMatcher{{Name: "alertname", Value: "NodeCPUHigh"}, {Name: "node", Value: "n1"}},
		DurationMinutes: 60,
	})
	if err != nil || created["silenceID"] != "sil-1" {
		t.Fatalf("创建静默失败：%+v %v", created, err)
	}
	if silenceBody["createdBy"] != "infra-ops" || silenceBody["comment"] != "infra-ops 控制台静默" || silenceBody["startsAt"] == "" || silenceBody["endsAt"] == "" {
		t.Fatalf("静默请求体错误：%+v", silenceBody)
	}
	if _, err := v.createSilence(ctx, silenceRequest{Matchers: []silenceMatcher{{Name: "node", Value: "n1"}}, DurationMinutes: 30, Comment: " 计划维护 "}); err != nil {
		t.Fatal(err)
	}
	if silenceBody["comment"] != "计划维护" {
		t.Fatalf("静默备注未修剪：%v", silenceBody["comment"])
	}
	for _, id := range []string{"", "../x", strings.Repeat("a", 81), "bad/id"} {
		if err := v.deleteSilence(ctx, id); err == nil {
			t.Fatalf("非法静默 ID 应拒绝：%q", id)
		}
	}
	if err := v.deleteSilence(ctx, "sil-1"); err != nil || len(deleteMethods) != 1 || deleteMethods[0] != "DELETE" {
		t.Fatalf("解除静默请求异常：%v %v", err, deleteMethods)
	}
}
