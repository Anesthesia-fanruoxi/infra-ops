package k8s

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"
)

func threshold(v float64) *float64 { return &v }

func TestRuleCatalogAndDefaults(t *testing.T) {
	required := []string{
		"node-not-ready", "node-cpu-high", "node-memory-high", "disk-usage-high", "inode-usage-high",
		"pvc-usage-high", "pod-pending-long", "pod-failed", "crashloopbackoff", "imagepullbackoff",
		"container-restarts", "oomkilled", "deployment-unavailable", "statefulset-not-ready",
		"daemonset-not-ready", "cpu-overcommit", "memory-overcommit", "network-error-rate",
		"target-down", "vmagent-write-error", "vm-storage-high", "kubelet-cert-expiring", "kubelet-cert-expired",
	}
	catalog := ruleMetricCatalog()
	seen := map[string]bool{}
	for _, m := range catalog {
		seen[m.Key] = true
		if m.Expression == "" || m.Name == "" || m.DefaultID == "" || m.DefaultAlertName == "" {
			t.Fatalf("指标目录项不完整：%+v", m)
		}
		if strings.Count(m.Expression, ")") != strings.Count(m.Expression, "(") {
			t.Fatalf("指标 %s 表达式括号不匹配：%s", m.Key, m.Expression)
		}
	}
	for _, key := range required {
		if !seen[key] {
			t.Fatal("缺少默认规则指标", key)
		}
	}
	for _, m := range catalog {
		if m.Key == "kubelet-cert-expiring" || m.Key == "kubelet-cert-expired" {
			if !strings.Contains(m.Expression, "kubelet_cert_expiry_timestamp_seconds") {
				t.Fatalf("%s 必须使用真实证书探针指标：%s", m.Key, m.Expression)
			}
		}
	}
	rules := defaultAlertRules()
	if len(rules) != len(catalog) {
		t.Fatalf("默认规则 %d 条，目录 %d 条", len(rules), len(catalog))
	}
	for i := range rules {
		if err := normalizeRule(&rules[i], false); err != nil {
			t.Fatalf("默认规则 %s 校验失败：%v", rules[i].ID, err)
		}
		if rules[i].Expr == "" || !rules[i].Enabled || !rules[i].Builtin {
			t.Fatalf("默认规则状态异常：%+v", rules[i])
		}
	}
	text, err := generateRulesYAML(rules)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(text, "alert:") != len(rules) {
		t.Fatalf("YAML 规则数量不匹配：%d", strings.Count(text, "alert:"))
	}
	for _, want := range []string{"NodeNotReady", "NodeCPUHigh", "KubeletCertExpired", "severity:", "rule_id:", "threshold:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("规则 YAML 缺少 %s", want)
		}
	}
	// 证书探针脚本必须真实读取 TLS 证书有效期并导入指标
	for _, want := range []string{"kubelet_cert_expiry_timestamp_seconds", "kubelet_cert_probe_success", "notAfter", "PROBE_INTERVAL"} {
		if !strings.Contains(certProberScript, want) {
			t.Fatalf("证书探针脚本缺少 %s", want)
		}
	}
}

func TestRuleBuildAndValidation(t *testing.T) {
	base := alertRule{ID: "testcpu", Name: "节点 CPU 告警", Target: "node", Mode: "visual", Metric: "node-cpu-high", Scope: "cluster", Operator: ">", Threshold: threshold(85), For: "5m", Severity: "warning", Enabled: true}
	r := base
	if err := normalizeRule(&r, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Expr, `node_cpu_seconds_total`) || !strings.HasSuffix(r.Expr, " > 85") || strings.Contains(r.Expr, "{{") {
		t.Fatalf("节点 CPU 表达式生成异常：%s", r.Expr)
	}
	if r.Unit != "%" {
		t.Fatalf("可视化指标单位应自动填充：%q", r.Unit)
	}
	r = base
	r.Node = "node-a"
	r.Scope = "node"
	if err := normalizeRule(&r, false); err != nil || !strings.Contains(r.Expr, `node="node-a"`) {
		t.Fatalf("节点范围过滤未生成：%v %s", err, r.Expr)
	}
	r = base
	r.Metric = "pod-failed"
	r.Target = "pod"
	r.Scope = "namespace"
	r.Namespace = "prod"
	r.Operator = ">"
	r.Threshold = threshold(0)
	if err := normalizeRule(&r, false); err != nil || !strings.Contains(r.Expr, `namespace="prod"`) {
		t.Fatalf("命名空间范围过滤未生成：%v %s", err, r.Expr)
	}
	r = base
	r.Metric = "pod-failed"
	r.Target = "pod"
	r.Scope = "workload"
	r.Namespace = "prod"
	r.Workload = "web.app"
	r.Threshold = threshold(0)
	if err := normalizeRule(&r, false); err != nil || !strings.Contains(r.Expr, `namespace="prod"`) || !strings.Contains(r.Expr, `pod=~"^web\\.app.*"`) {
		t.Fatalf("工作负载范围过滤未生成：%v %s", err, r.Expr)
	}
	// 作用域非法与缺字段
	for name, mutate := range map[string]func(*alertRule){
		"空阈值":   func(r *alertRule) { r.Threshold = nil },
		"非法运算符": func(r *alertRule) { r.Operator = "=>" },
		"未知指标":  func(r *alertRule) { r.Metric = "not-exist" },
		"命名空间缺失": func(r *alertRule) {
			r.Metric = "pod-failed"
			r.Target = "pod"
			r.Scope = "namespace"
			r.Namespace = ""
			r.Threshold = threshold(0)
		},
		"节点非法":    func(r *alertRule) { r.Scope = "node"; r.Node = "../bad" },
		"工作负载缺失":  func(r *alertRule) { r.Metric = "pod-failed"; r.Target = "pod"; r.Scope = "workload"; r.Workload = " " },
		"目标非法":    func(r *alertRule) { r.Target = "unknown" },
		"级别非法":    func(r *alertRule) { r.Severity = "fatal" },
		"时长非法":    func(r *alertRule) { r.For = "abc" },
		"时长超限":    func(r *alertRule) { r.For = "25h" },
		"时长负数":    func(r *alertRule) { r.For = "-1m" },
		"模式非法":    func(r *alertRule) { r.Mode = "magic" },
		"阈值 NaN":  func(r *alertRule) { r.Threshold = threshold(math.NaN()) },
		"渠道非法":    func(r *alertRule) { r.Channels = []string{"bad id!"} },
		"范围非法":    func(r *alertRule) { r.Scope = "world" },
		"表达式过长":   func(r *alertRule) { r.Mode = "expr"; r.Expr = strings.Repeat("a", 5000) },
		"表达式含NUL": func(r *alertRule) { r.Mode = "expr"; r.Expr = "up\x00" },
	} {
		rr := base
		rr.Channels = []string{}
		if name == "空阈值" || name == "阈值 NaN" || name == "非法运算符" || name == "未知指标" || name == "命名空间缺失" || name == "节点非法" || name == "工作负载缺失" || name == "目标非法" || name == "级别非法" || name == "时长非法" || name == "时长超限" || name == "时长负数" || name == "模式非法" || name == "渠道非法" || name == "范围非法" || name == "表达式过长" || name == "表达式含NUL" {
			mutate(&rr)
		}
		if err := normalizeRule(&rr, false); err == nil {
			t.Fatalf("%s 应校验失败：%+v", name, rr)
		}
	}
	// 高级自定义表达式允许不设阈值
	exprRule := alertRule{ID: "custom-expr", Name: "自定义表达式", Target: "cluster", Mode: "expr", Expr: "up == 0", Severity: "critical", For: "1m", Enabled: true}
	if err := normalizeRule(&exprRule, false); err != nil {
		t.Fatalf("高级表达式规则不应强制阈值：%v", err)
	}
	if exprRule.Expr != "up == 0" {
		t.Fatal("高级表达式不应被改写")
	}
	emptyExpr := exprRule
	emptyExpr.Expr = "   "
	if err := normalizeRule(&emptyExpr, false); err == nil {
		t.Fatal("空表达式应被拒绝")
	}
	// 自动生成 ID 与 ID 校验
	noID := base
	noID.ID = ""
	if err := normalizeRule(&noID, false); err == nil {
		t.Fatal("未开启生成时缺 ID 应失败")
	}
	if err := normalizeRule(&noID, true); err != nil || !ruleIDPattern(noID.ID) {
		t.Fatalf("自动 ID 生成失败：%v %q", err, noID.ID)
	}
	// 持续时间解析与格式化
	for text, want := range map[string]string{"0": "0s", "0s": "0s", "60s": "1m", "1m": "1m", "120m": "2h", "1h30m": "90m"} {
		d, err := parseRuleDuration(text)
		if err != nil || formatRuleDuration(d) != want {
			t.Fatalf("时长 %q -> %q err=%v", text, formatRuleDuration(d), err)
		}
	}
	if _, err := parseRuleDuration("tomorrow"); err == nil {
		t.Fatal("非法时长应报错")
	}
	if escapeRegex("a.b+c") != `a\.b\+c` {
		t.Fatal("asc 正则转义错误", escapeRegex("a.b+c"))
	}
}

func TestGenerateRulesYAML(t *testing.T) {
	enabled := defaultAlertRules()[1]
	enabled.ID = "custom-enabled"
	enabled.Name = "自定义节点 CPU"
	enabled.Target = "node"
	enabled.Channels = []string{"c1", "c2"}
	enabled.Threshold = threshold(75)
	enabled.Description = "CPU 告警"
	disabled := defaultAlertRules()[2]
	disabled.ID = "disabled-rule"
	disabled.Enabled = false
	expr := alertRule{ID: "expr-rule", Name: "高级表达式", Target: "pod", Mode: "expr", Expr: `max by(namespace,pod)(kube_pod_status_phase{phase="Failed"}) > 0`, Severity: "critical", For: "0s", Enabled: true, Channels: []string{}}
	text, err := generateRulesYAML([]alertRule{enabled, disabled, expr})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "disabled-rule") || strings.Contains(text, "disabled_rule") {
		t.Fatal("禁用规则不应写入 YAML")
	}
	var doc struct {
		Groups []struct {
			Name     string `yaml:"name"`
			Interval string `yaml:"interval"`
			Rules    []struct {
				Alert       string            `yaml:"alert"`
				Expr        string            `yaml:"expr"`
				For         string            `yaml:"for"`
				Labels      map[string]string `yaml:"labels"`
				Annotations map[string]string `yaml:"annotations"`
			} `yaml:"rules"`
		} `yaml:"groups"`
	}
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatal(err, text)
	}
	if len(doc.Groups) != 1 || doc.Groups[0].Interval != "30s" || len(doc.Groups[0].Rules) != 2 {
		t.Fatalf("YAML 结构错误：%+v", doc)
	}
	first := doc.Groups[0].Rules[0]
	if first.Labels["severity"] != "warning" || first.Labels["rule_id"] != "custom-enabled" || first.Labels["rule_name"] != "自定义节点 CPU" || first.Labels["channel_ids"] != "c1,c2" {
		t.Fatalf("标签生成错误：%+v", first.Labels)
	}
	if first.For != "5m" || !strings.Contains(first.Expr, "> 75") || first.Annotations["value"] != "{{ $value }}" || !strings.Contains(first.Annotations["threshold"], "75%") {
		t.Fatalf("注释或表达式生成错误：%+v", first)
	}
	if first.Annotations["summary"] != "自定义节点 CPU · 节点 {{ $labels.node }}" {
		t.Fatalf("节点 summary 模板错误：%q", first.Annotations["summary"])
	}
	second := doc.Groups[0].Rules[1]
	if second.For != "" || second.Labels["channel_ids"] != "" || second.Alert != "InfraOps_expr_rule" || second.Expr != expr.Expr {
		t.Fatalf("高级规则生成错误：%+v", second)
	}
	if second.Annotations["threshold"] != "" || !strings.Contains(second.Annotations["description"], "当前值") {
		t.Fatalf("无阈值规则的注释异常：%+v", second.Annotations)
	}
	if _, err := generateRulesYAML([]alertRule{{ID: "bad", Name: "坏规则", Target: "node", Mode: "visual", Metric: "node-cpu-high", Operator: ">", Threshold: threshold(1), For: "5m", Severity: "warning", Enabled: true}}); err != nil {
		// 生成阶段也应校验规则
		t.Fatal(err)
	}
	bad := enabled
	bad.Mode = "expr"
	bad.Expr = ""
	if _, err := generateRulesYAML([]alertRule{bad}); err == nil {
		t.Fatal("生成 YAML 时非法表达式应报错")
	}
}

func TestRulesPersistenceAndPreview(t *testing.T) {
	var mu sync.Mutex
	var stored object
	reloadStatus := 200
	previewBody := resultJSON(vmPoints(
		object{"metric": object{"node": "n1"}, "value": "91.5"},
		object{"metric": object{"node": "n2"}, "value": "NaN"},
	))
	previewErr := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == rulesConfigMapPath && r.Method == "GET":
			if stored == nil {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(stored)
		case r.URL.Path == "/api/v1/namespaces/"+monitorNS+"/configmaps" && r.Method == "POST":
			var body object
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				w.WriteHeader(400)
				return
			}
			meta := obj(body["metadata"])
			meta["uid"] = "cm-1"
			meta["resourceVersion"] = "7"
			stored = body
		case r.URL.Path == rulesConfigMapPath && r.Method == "PATCH":
			if stored == nil {
				http.NotFound(w, r)
				return
			}
			var body object
			if json.NewDecoder(r.Body).Decode(&body) != nil || obj(body["metadata"])["resourceVersion"] != "7" {
				w.WriteHeader(409)
				return
			}
			obj(stored["data"])["model.json"] = obj(body["data"])["model.json"]
			obj(stored["data"])["rules.yml"] = obj(body["data"])["rules.yml"]
			stored["metadata"] = object{"name": rulesConfigMap, "namespace": monitorNS, "resourceVersion": "7", "uid": "cm-1"}
		case r.URL.Path == vmalertReloadPath && r.Method == "POST":
			w.WriteHeader(reloadStatus)
		case strings.HasSuffix(r.URL.Path, "/api/v1/query") && r.Method == "GET":
			if previewErr {
				fmt.Fprint(w, `{"status":"error","error":"parse error: unexpected identifier"}`)
				return
			}
			if r.URL.Query().Get("timeout") == "" {
				t.Error("即时查询必须携带超时")
			}
			fmt.Fprint(w, previewBody)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	v := connection{Server: server.URL, Token: "t", CA: ca}
	ctx := context.Background()

	rules, configured, err := v.loadRules(ctx)
	if err != nil || configured || len(rules) != len(ruleMetricCatalog()) {
		t.Fatalf("缺配置时应回退内置默认规则：%v %v %d", err, configured, len(rules))
	}
	saved, warning, err := v.saveRules(ctx, rules[:2])
	if err != nil || warning != "" || len(saved) != 2 || stored == nil {
		t.Fatalf("保存规则失败：%v %q", err, warning)
	}
	data := obj(stored["data"])
	if !strings.Contains(str(data["rules.yml"]), "rules:") || !strings.Contains(str(data["model.json"]), `"version":1`) {
		t.Fatal("规则 ConfigMap 数据不完整")
	}
	loaded, configured, err := v.loadRules(ctx)
	if err != nil || !configured || len(loaded) != 2 {
		t.Fatalf("重新加载规则失败：%v %v %d", err, configured, len(loaded))
	}
	// 保存重复 ID 应拒绝且不覆盖已有配置
	dup := append([]alertRule{}, rules[:2]...)
	dup[1].ID = dup[0].ID
	if _, _, err := v.saveRules(ctx, dup); err == nil {
		t.Fatal("重复规则 ID 应拒绝")
	}
	// vmalert 不存在（旧版套件）时返回明确 warning，配置仍保存
	reloadStatus = 404
	saved, warning, err = v.saveRules(ctx, rules[:1])
	if err != nil || len(saved) != 1 || !strings.Contains(warning, "vmalert") || !strings.Contains(warning, "升级") {
		t.Fatalf("重载缺失应提示升级：%v %q", err, warning)
	}
	reloadStatus = 200

	// 预览：非法样本被过滤；展示对象与单位格式化
	preview, err := v.previewRule(ctx, testVMProxy, alertRule{Mode: "visual", Metric: "node-cpu-high", Scope: "cluster", Operator: ">", Threshold: threshold(85), Target: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Count != 1 || len(preview.Series) != 1 || preview.Series[0]["object"] != "n1" || preview.Series[0]["display"] != "91.5%" {
		t.Fatalf("预览结果异常：%+v", preview)
	}
	if !strings.Contains(preview.Expr, "node_cpu_seconds_total") || !strings.HasSuffix(preview.Expr, " > 85") {
		t.Fatalf("预览表达式异常：%s", preview.Expr)
	}
	// 大于 50 条时截断但保留总数
	var many []object
	for i := 0; i < 55; i++ {
		many = append(many, object{"metric": object{"node": fmt.Sprintf("n%02d", i)}, "value": "50"})
	}
	previewBody = resultJSON(vmPoints(many...))
	preview, err = v.previewRule(ctx, testVMProxy, alertRule{Mode: "visual", Metric: "node-cpu-high", Scope: "cluster", Operator: ">", Threshold: threshold(1)})
	if err != nil || preview.Count != 55 || len(preview.Series) != 50 || !preview.Truncated {
		t.Fatalf("预览截断逻辑异常：%+v %v", preview, err)
	}
	// 表达式校验错误需带可读前缀
	previewErr = true
	if _, err := v.previewRule(ctx, testVMProxy, alertRule{Mode: "expr", Expr: "bad expr"}); err == nil || !strings.Contains(err.Error(), "表达式校验失败") || !strings.Contains(err.Error(), "PromQL 表达式语法错误") {
		t.Fatalf("表达式错误提示异常：%v", err)
	}
}
