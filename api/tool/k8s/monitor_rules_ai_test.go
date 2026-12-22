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

	"infra-ops/common/aiopenai"
)

type fakeRuleAIChat struct {
	mu       sync.Mutex
	reply    string
	model    string
	err      error
	requests int
	messages []aiopenai.Message
}

func (c *fakeRuleAIChat) Chat(_ context.Context, msgs []aiopenai.Message) (*aiopenai.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests++
	c.messages = append([]aiopenai.Message(nil), msgs...)
	if c.err != nil {
		return nil, c.err
	}
	return &aiopenai.Result{Content: c.reply, Model: c.model}, nil
}

func (c *fakeRuleAIChat) lastMessages() []aiopenai.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]aiopenai.Message(nil), c.messages...)
}

type aiRuleFake struct {
	mu      sync.Mutex
	objects map[string]object
	reloads int
}

func newAIRuleFake(rules []alertRule) *aiRuleFake {
	doc := rulesDocument{Version: 1, Rules: rules}
	model, _ := json.Marshal(doc)
	return &aiRuleFake{objects: map[string]object{
		rulesConfigMapPath: {
			"kind": "ConfigMap",
			"metadata": object{
				"name": rulesConfigMap, "namespace": monitorNS,
				"resourceVersion": "1", "uid": "cm-rules",
			},
			"data": object{"model.json": string(model), "rules.yml": "groups: []\n"},
		},
	}}
}

func (f *aiRuleFake) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	writeJSON := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	switch {
	case r.Method == http.MethodGet && path == suiteVMPath:
		writeJSON(200, object{
			"metadata": object{
				"name": "vmsingle", "namespace": monitorNS,
				"labels":      object{"app.kubernetes.io/managed-by": "infra-ops"},
				"annotations": object{"infra-ops.io/manifest": "svc"},
			},
			"spec": object{
				"type":     "ClusterIP",
				"selector": object{"app.kubernetes.io/part-of": "infra-ops-monitor", "app": "vmsingle"},
				"ports":    []object{{"port": 8428}},
			},
		})
		return
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/proxy/api/v1/query_range"):
		writeJSON(200, object{"status": "success", "data": object{"result": []object{{
			"metric": object{"node": "n1"},
			"values": [][]any{{1, "20"}, {2, "30"}, {3, "40"}, {4, "60"}, {5, "50"}},
		}}}})
		return
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/proxy/api/v1/query"):
		writeJSON(200, object{"status": "success", "data": object{"result": []object{
			{"metric": object{"node": "n1"}, "value": []any{1, "50"}},
		}}})
		return
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/proxy/api/v2/alerts"):
		writeJSON(200, []object{{
			"fingerprint": "fp1",
			"labels": object{
				"alertname": "NodeCPUHigh", "severity": "warning", "rule_id": "nodecpu",
				"rule_name": "节点 CPU 使用率过高", "node": "n1",
			},
			"annotations": object{"value": "60", "threshold": "> 85%", "summary": "节点 CPU 使用率过高 · n1"},
			"startsAt":    "2026-12-18T09:00:00Z", "endsAt": "0001-01-01T00:00:00Z",
			"status": object{"state": "active", "silencedBy": []string{}, "inhibitedBy": []string{}},
		}})
		return
	case r.Method == http.MethodPost && path == vmalertReloadPath:
		f.reloads++
		w.WriteHeader(200)
		return
	case r.Method == http.MethodGet && (path == rulesConfigMapPath || path == rulesAIConfigMapPath):
		live := f.objects[path]
		if live == nil {
			http.NotFound(w, r)
			return
		}
		writeJSON(200, live)
		return
	case r.Method == http.MethodPost && path == "/api/v1/namespaces/"+monitorNS+"/configmaps":
		var body object
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			w.WriteHeader(400)
			return
		}
		meta := obj(body["metadata"])
		key := path + "/" + str(meta["name"])
		if f.objects[key] != nil {
			w.WriteHeader(409)
			return
		}
		meta["resourceVersion"] = "1"
		meta["uid"] = "cm-" + str(meta["name"])
		f.objects[key] = body
		writeJSON(201, body)
		return
	case r.Method == http.MethodPatch && (path == rulesConfigMapPath || path == rulesAIConfigMapPath):
		live := f.objects[path]
		if live == nil {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var patch object
		if json.Unmarshal(raw, &patch) != nil {
			w.WriteHeader(400)
			return
		}
		liveMeta := obj(live["metadata"])
		patchMeta := obj(patch["metadata"])
		if patchMeta["resourceVersion"] != liveMeta["resourceVersion"] {
			w.WriteHeader(409)
			return
		}
		if data := obj(patch["data"]); data != nil {
			dataCopy := object{}
			for k, v := range data {
				dataCopy[k] = v
			}
			live["data"] = dataCopy
		}
		liveMeta["resourceVersion"] = fmt.Sprintf("%d", len(f.objects)+2)
		f.objects[path] = live
		writeJSON(200, live)
		return
	default:
		http.NotFound(w, r)
	}
}

func newAIRuleConnection(t *testing.T, rules []alertRule) (connection, *aiRuleFake, func()) {
	t.Helper()
	fake := newAIRuleFake(rules)
	server := httptest.NewTLSServer(http.HandlerFunc(fake.handler))
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	return connection{Server: server.URL, Token: "t", CA: ca}, fake, server.Close
}

func aiSeedRules() []alertRule {
	all := defaultAlertRules()
	out := make([]alertRule, 0, 2)
	for _, rule := range all {
		if rule.ID == "nodecpu" || rule.ID == "podfailed" {
			out = append(out, rule)
		}
	}
	return out
}

func TestBuildRuleAIMessagesAndParse(t *testing.T) {
	rules := aiSeedRules()
	snapshot := ruleAISnapshot{
		Window: "7d", CollectedAt: "2026-12-18T10:00:00Z",
		Rules: []ruleAIDataRule{{
			RuleID: "nodecpu", RuleName: "节点 CPU 使用率过高", SeriesCount: 1,
			Series: []ruleAIDataSeries{{Object: "n1", Samples: 5, Min: 20, Avg: 40, P95: 60, Max: 60, Last: 50}},
		}},
	}
	history := []ruleAIRun{{At: "2026-12-18T09:00:00Z", Status: "changed", Summary: "上次调整", Changes: []ruleAIChange{{Action: "update", RuleID: "nodecpu", Reason: "旧原因"}}}}
	msgs := buildRuleAIMessages(rules, snapshot, history)
	if len(msgs) != 2 || msgs[0].Role != "system" || msgs[1].Role != "user" {
		t.Fatalf("提示词消息结构错误：+%v", msgs)
	}
	for _, want := range []string{
		"只能输出一个严格合法的 JSON 对象", `"threshold": 75`, `"action": "create"`,
		"2 小时内", "8 个 update", "3 个 create",
	} {
		if !strings.Contains(msgs[0].Content, want) {
			t.Fatalf("系统提示词缺少 %q", want)
		}
	}
	for _, want := range []string{
		"nodecpu", "过去 7 天指标数据摘要", `"p95":60`, `"avg":40`, "上次调整", "可用可视化指标目录", "node-cpu-high",
	} {
		if !strings.Contains(msgs[1].Content, want) {
			t.Fatalf("用户提示词缺少 %q", want)
		}
	}
	if strings.Contains(msgs[1].Content, "password") || strings.Contains(msgs[1].Content, "webhook") {
		t.Fatal("提示词不应包含凭据字段")
	}

	fenced := "说明文字\n```json\n{\"summary\":\"ok\",\"changes\":[{\"action\":\"update\",\"rule_id\":\"nodecpu\",\"reason\":\"r\",\"fields\":{\"threshold\":75}}]}\n```\n"
	parsed, err := parseRuleAIResponse(fenced)
	if err != nil || parsed.Summary != "ok" || len(parsed.Changes) != 1 || parsed.Changes[0].RuleID != "nodecpu" || parsed.Changes[0].Fields == nil || *parsed.Changes[0].Fields.Threshold != 75 {
		t.Fatalf("JSON 解析失败：%+v %v", parsed, err)
	}
	empty, err := parseRuleAIResponse(`{"changes":[]}`)
	if err != nil || empty.Summary == "" || len(empty.Changes) != 0 {
		t.Fatalf("空建议解析错误：%+v %v", empty, err)
	}
	for _, bad := range []string{"", "not json", "```json\n{bad}\n```"} {
		if _, err := parseRuleAIResponse(bad); err == nil {
			t.Fatalf("非法 AI 响应应报错：%q", bad)
		}
	}
}

func TestAnalyzeMonitorRulesAppliesValidatedSuggestions(t *testing.T) {
	rules := aiSeedRules()
	v, fake, closeFn := newAIRuleConnection(t, rules)
	defer closeFn()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	chat := &fakeRuleAIChat{
		model: "fake-model",
		reply: `{"summary":"节点 CPU 阈值偏高，补充节点负载规则","changes":[
			{"action":"update","rule_id":"nodecpu","reason":"P95 仅 60%，阈值 85% 过高","fields":{"threshold":75,"description":"CPU 持续偏高时触发"}},
			{"action":"create","reason":"节点负载持续偏高","rule":{"name":"节点负载过高","description":"1 分钟负载超过 4","target":"node","mode":"expr","expr":"node_load1 > 4","for":"5m","severity":"warning"}}
		]}`,
	}
	run := analyzeMonitorRules(context.Background(), v, chat, nil, now)
	if run.Status != "changed" || run.Model != "fake-model" || len(run.Changes) != 2 || run.Error != "" {
		t.Fatalf("AI 分析结果异常：%+v", run)
	}
	if run.Changes[0].Action != "update" || run.Changes[0].RuleID != "nodecpu" || !strings.Contains(run.Changes[0].Before, "85") || !strings.Contains(run.Changes[0].After, "75") {
		t.Fatalf("更新变更记录错误：%+v", run.Changes[0])
	}
	if run.Changes[1].Action != "create" || run.Changes[1].RuleName != "节点负载过高" || !strings.Contains(run.Changes[1].After, "持续 5m") {
		t.Fatalf("新增变更记录错误：%+v", run.Changes[1])
	}
	msgs := chat.lastMessages()
	if len(msgs) != 2 || !strings.Contains(msgs[1].Content, `"p95":60`) || !strings.Contains(msgs[1].Content, `"avg":40`) {
		t.Fatal("AI 提示词未包含采集到的指标数据")
	}
	if !strings.Contains(msgs[1].Content, `"ruleName":"节点 CPU 使用率过高"`) || !strings.Contains(msgs[1].Content, `"count":1`) {
		t.Fatal("AI 提示词未包含当前告警摘要")
	}
	fake.mu.Lock()
	reloads := fake.reloads
	fake.mu.Unlock()
	if reloads != 1 {
		t.Fatalf("规则变更后应重载 vmalert 一次，实际 %d", reloads)
	}
	updated, configured, err := v.loadRules(context.Background())
	if err != nil || !configured {
		t.Fatalf("读取更新后的规则失败：%v %v", err, configured)
	}
	var updatedCPU, added *alertRule
	for i := range updated {
		switch updated[i].ID {
		case "nodecpu":
			updatedCPU = &updated[i]
		case "":
		default:
			if updated[i].Name == "节点负载过高" {
				added = &updated[i]
			}
		}
	}
	if updatedCPU == nil || updatedCPU.Threshold == nil || *updatedCPU.Threshold != 75 || updatedCPU.Description != "CPU 持续偏高时触发" {
		t.Fatalf("节点 CPU 规则未按建议更新：%+v", updatedCPU)
	}
	if added == nil || added.Mode != "expr" || added.Expr != "node_load1 > 4" || !added.Enabled || added.Builtin || added.Source != "ai" || len(added.Channels) != 0 {
		t.Fatalf("AI 新增规则字段异常：%+v", added)
	}
	if !ruleIDPattern(added.ID) || added.ID == "nodecpu" {
		t.Fatalf("AI 新增规则 ID 无效：%q", added.ID)
	}
}

func TestAnalyzeMonitorRulesSkipsCooldownAndDuplicate(t *testing.T) {
	rules := aiSeedRules()
	v, fake, closeFn := newAIRuleConnection(t, rules)
	defer closeFn()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	first := &fakeRuleAIChat{
		model: "fake-model",
		reply: `{"summary":"调整第一次","changes":[
			{"action":"update","rule_id":"nodecpu","reason":"P95 低","fields":{"threshold":75}},
			{"action":"create","reason":"补充负载","rule":{"name":"节点负载过高","description":"负载高","target":"node","mode":"expr","expr":"node_load1 > 4","for":"5m","severity":"warning"}}
		]}`,
	}
	run := analyzeMonitorRules(context.Background(), v, first, nil, now)
	if run.Status != "changed" || len(run.Changes) != 2 {
		t.Fatalf("首次分析应应用两条建议：%+v", run)
	}
	second := &fakeRuleAIChat{
		model: "fake-model",
		reply: `{"summary":"再次调整","changes":[
			{"action":"update","rule_id":"nodecpu","reason":"再降阈值","fields":{"threshold":65}},
			{"action":"create","reason":"重复新增","rule":{"name":"节点负载过高","description":"负载高","target":"node","mode":"expr","expr":"node_load1 > 6","for":"5m","severity":"warning"}}
		]}`,
	}
	next := analyzeMonitorRules(context.Background(), v, second, []ruleAIRun{run}, now.Add(30*time.Minute))
	if next.Status != "no_changes" || len(next.Changes) != 0 || len(next.Skipped) != 2 {
		t.Fatalf("冷却/重名建议应被跳过：%+v", next)
	}
	joined := strings.Join(next.Skipped, " | ")
	if !strings.Contains(joined, "2 小时内") || !strings.Contains(joined, "同名规则") {
		t.Fatalf("跳过原因不完整：%s", joined)
	}
	fake.mu.Lock()
	reloads := fake.reloads
	fake.mu.Unlock()
	if reloads != 1 {
		t.Fatalf("无变化时不应再次保存/重载，实际重载 %d 次", reloads)
	}
}

func TestApplyRuleAISuggestionGuards(t *testing.T) {
	rules := aiSeedRules()
	v, _, closeFn := newAIRuleConnection(t, rules)
	defer closeFn()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	current := rules
	proxy := testVMProxy
	_, changes, skipped, err := v.applyRuleAISuggestions(ctx, proxy, current, nil, ruleAIResponse{Changes: []ruleAIChangeSuggestion{
		{Action: "update", RuleID: "nodecpu", Fields: &ruleAIFields{Threshold: threshold(86)}},   // 幅度不足 5%
		{Action: "update", RuleID: "nodecpu", Fields: &ruleAIFields{Threshold: threshold(100)}},  // 百分比越界
		{Action: "update", RuleID: "podfailed", Fields: &ruleAIFields{Threshold: threshold(-1)}}, // 负数
	}}, nil, now)
	if err != nil || len(changes) != 0 || len(skipped) != 3 {
		t.Fatalf("风险建议应全部拦截：changes=%+v skipped=%v err=%v", changes, skipped, err)
	}
	joined := strings.Join(skipped, " | ")
	if !strings.Contains(joined, "5%") || !strings.Contains(joined, "1~99") || !strings.Contains(joined, "不能为负数") {
		t.Fatalf("拦截原因不完整：%s", joined)
	}
	// 高级表达式规则不允许自动改阈值
	exprRules := append([]alertRule{}, current...)
	exprRules[0] = alertRule{ID: "expr1", Name: "自定义表达式", Target: "cluster", Mode: "expr", Expr: "up == 0", For: "1m", Severity: "critical", Enabled: true}
	_, changes, skipped, err = v.applyRuleAISuggestions(ctx, proxy, exprRules, nil, ruleAIResponse{Changes: []ruleAIChangeSuggestion{
		{Action: "update", RuleID: "expr1", Fields: &ruleAIFields{Threshold: threshold(1)}},
	}}, nil, now)
	if err != nil || len(changes) != 0 || len(skipped) != 1 || !strings.Contains(skipped[0], "高级表达式") {
		t.Fatalf("高级表达式阈值更新应被拒绝：changes=%+v skipped=%v err=%v", changes, skipped, err)
	}
}

func TestRuleAIStatePersistenceAndConfig(t *testing.T) {
	v, _, closeFn := newAIRuleConnection(t, aiSeedRules())
	defer closeFn()
	ctx := context.Background()
	state, cfg, err := v.loadRuleAIState(ctx)
	if err != nil || cfg.Enabled || state.Version != 1 || len(state.History) != 0 {
		t.Fatalf("默认 AI 状态错误：%+v %+v %v", state, cfg, err)
	}
	if err := v.saveRuleAIConfig(ctx, true); err != nil {
		t.Fatal(err)
	}
	_, cfg, err = v.loadRuleAIState(ctx)
	if err != nil || !cfg.Enabled {
		t.Fatalf("启用配置未保存：%+v %v", cfg, err)
	}
	run := ruleAIRun{
		At: "2026-12-18T10:00:00Z", Status: "no_changes", Summary: "保持现状", Model: "m", DurationMs: 1234,
		Changes: []ruleAIChange{}, Skipped: []string{"跳过项"},
	}
	state, _, err = v.loadRuleAIState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.recordRuleAIRun(ctx, state, run); err != nil {
		t.Fatal(err)
	}
	// 保存配置不能覆盖已有运行记录
	if err := v.saveRuleAIConfig(ctx, false); err != nil {
		t.Fatal(err)
	}
	loaded, cfg, err := v.loadRuleAIState(ctx)
	if err != nil || cfg.Enabled {
		t.Fatalf("关闭配置未生效：%+v %v", cfg, err)
	}
	if loaded.LastRunAt != run.At || loaded.LastStatus != "no_changes" || loaded.LastSummary != "保持现状" || len(loaded.History) != 1 || loaded.History[0].DurationMs != 1234 {
		t.Fatalf("运行记录未正确保留：%+v", loaded)
	}
}

func TestAnalyzeMonitorRulesErrors(t *testing.T) {
	v, _, closeFn := newAIRuleConnection(t, aiSeedRules())
	defer closeFn()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	run := analyzeMonitorRules(context.Background(), v, &fakeRuleAIChat{err: fmt.Errorf("model unreachable")}, nil, now)
	if run.Status != "error" || !strings.Contains(run.Error, "调用 AI 模型失败") || run.Error == "" || run.Summary != "AI 规则分析失败" {
		t.Fatalf("模型失败应记录错误状态：%+v", run)
	}
	bad := &fakeRuleAIChat{reply: "not-json"}
	run = analyzeMonitorRules(context.Background(), v, bad, nil, now)
	if run.Status != "error" || !strings.Contains(run.Error, "JSON") {
		t.Fatalf("非法响应应记录解析错误：%+v", run)
	}
}

func TestRuleAIRunDue(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		last string
		want bool
	}{
		{"", true},
		{"bad-time", true},
		{now.Add(-59 * time.Minute).Format(time.RFC3339), false},
		{now.Add(-time.Hour).Format(time.RFC3339), true},
		{now.Add(-61 * time.Minute).Format(time.RFC3339), true},
	}
	for _, c := range cases {
		if got := ruleAIRunDue(c.last, now); got != c.want {
			t.Fatalf("ruleAIRunDue(%q)=%v，期望 %v", c.last, got, c.want)
		}
	}
}
