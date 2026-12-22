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

	"gopkg.in/yaml.v3"
)

// monitorMock 是测试用最小 Kubernetes API + VictoriaMetrics/Alertmanager/适配器代理。
type monitorMock struct {
	mu        sync.Mutex
	objects   map[string]object
	failOnce  bool
	failProbe bool
	queries   []string
	alerts    string
	history   string
	notify    string
	// 特殊路径回调（PVC 等 API 列表）
	extra func(w http.ResponseWriter, r *http.Request) bool
}

func newMonitorMock() *monitorMock {
	return &monitorMock{
		objects: map[string]object{},
		alerts:  `[]`,
		history: `{"items":[]}`,
		notify:  `{"items":[]}`,
	}
}

func (m *monitorMock) handler(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	path := r.URL.Path
	if r.Method == http.MethodGet {
		if x := m.objects[path]; x != nil {
			_ = json.NewEncoder(w).Encode(x)
			return
		}
		if m.proxyGet(w, r) {
			return
		}
		if m.extra != nil && m.extra(w, r) {
			return
		}
		if path == "/apis/rbac.authorization.k8s.io/v1/clusterrolebindings" || path == "/apis/rbac.authorization.k8s.io/v1/rolebindings" || strings.Contains(path, "/namespaces/"+monitorNS+"/") && !strings.Contains(strings.SplitN(path, "/namespaces/"+monitorNS+"/", 2)[1], "/") {
			fmt.Fprint(w, `{"items":[]}`)
			return
		}
		switch {
		case path == suiteVMPath:
			http.NotFound(w, r)
		case strings.HasSuffix(path, "/proxy/api/v2/alerts"):
			fmt.Fprint(w, m.alerts)
		case strings.HasSuffix(path, "/proxy/api/v2/silences"):
			fmt.Fprint(w, `[]`)
		case strings.HasSuffix(path, "/proxy/history"):
			fmt.Fprint(w, m.history)
		case strings.HasSuffix(path, "/proxy/notifications"):
			fmt.Fprint(w, m.notify)
		default:
			http.NotFound(w, r)
		}
		return
	}
	if r.Method == http.MethodDelete {
		live := m.objects[path]
		if live == nil {
			http.NotFound(w, r)
			return
		}
		var opts object
		if json.NewDecoder(r.Body).Decode(&opts) != nil || obj(opts["preconditions"])["uid"] != obj(live["metadata"])["uid"] || obj(live["metadata"])["resourceVersion"] != "42" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("dryRun") != "All" {
			if live["kind"] == "Namespace" && len(m.objects) != 1 {
				w.WriteHeader(http.StatusConflict)
				return
			}
			delete(m.objects, path)
		}
		return
	}
	if r.Method == http.MethodPatch {
		live := m.objects[path]
		if live == nil {
			http.NotFound(w, r)
			return
		}
		var patch object
		if json.NewDecoder(r.Body).Decode(&patch) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		meta := obj(patch["metadata"])
		if meta["resourceVersion"] != obj(live["metadata"])["resourceVersion"] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if r.URL.Query().Get("dryRun") != "All" {
			meta["uid"] = obj(live["metadata"])["uid"]
			meta["resourceVersion"] = "42"
			m.objects[path] = patch
		}
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if strings.HasSuffix(path, "/proxy/-/reload") {
		return
	}
	if strings.Contains(path, "/proxy/") {
		// 通知渠道测试 / 静默 / 其它 POST 代理
		switch {
		case strings.HasSuffix(path, "/proxy/api/v2/silences"):
			fmt.Fprint(w, `{"silenceID":"sil-1"}`)
		case strings.HasSuffix(path, "/proxy/api/v2/silence/sil-1"):
			return
		default:
			w.WriteHeader(http.StatusOK)
		}
		return
	}
	body, _ := io.ReadAll(r.Body)
	var x object
	if json.Unmarshal(body, &x) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	meta := obj(x["metadata"])
	if meta["namespace"] != nil && meta["namespace"] != monitorNS && !(strings.HasPrefix(str(meta["namespace"]), "infra-ops-nfs-") && strings.Contains(path, "/namespaces/"+str(meta["namespace"])+"/")) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	key := path + "/" + str(meta["name"])
	if m.objects[key] != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if r.URL.Query().Get("dryRun") == "All" {
		return
	}
	if m.failOnce && x["kind"] == "Deployment" {
		m.failOnce = false
		w.WriteHeader(http.StatusForbidden)
		return
	}
	meta["uid"] = key
	meta["resourceVersion"] = "42"
	m.objects[key] = x
}

func (m *monitorMock) proxyGet(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	q := r.URL.Query().Get("query")
	if strings.Contains(path, "/http:vmsingle:8428/proxy") {
		m.queries = append(m.queries, q)
		switch {
		case strings.HasSuffix(path, "/api/v1/query_range"):
			fmt.Fprint(w, `{"status":"success","data":{"result":[{"metric":{"container":"app"},"values":[[100,"12.5"]]}]}}`)
		case strings.HasSuffix(path, "/api/v1/query"):
			if q == "up" {
				fmt.Fprint(w, `{"status":"success","data":{"result":[{"metric":{"job":"cadvisor","instance":"n1:10250"},"value":[1,"0"]}]}}`)
				return true
			}
			if strings.Contains(q, `"probe"`) {
				if m.failProbe {
					http.Error(w, "timeout", 504)
					return true
				}
				fmt.Fprint(w, `{"status":"success","data":{"result":[{"metric":{"probe":"podCount"},"value":[1,"52"]},{"metric":{"probe":"up"},"value":[1,"123"]},{"metric":{"probe":"nodes"},"value":[1,"2"]}]}}`)
				return true
			}
			if q == dashboardQuery {
				fmt.Fprint(w, `{"status":"success","data":{"result":[{"metric":{"panel":"ready","node":"n1"},"value":[1,"0"]},{"metric":{"panel":"cpu","node":"n1"},"value":[1,"NaN"]}]}}`)
				return true
			}
			if strings.Contains(q, "kubelet_cert_expiry_timestamp_seconds") {
				fmt.Fprint(w, `{"status":"success","data":{"result":[]}}`)
				return true
			}
			fmt.Fprint(w, `{"status":"success","data":{"result":[]}}`)
		default:
			fmt.Fprint(w, `{"status":"success","data":{"result":[]}}`)
		}
		return true
	}
	if strings.Contains(path, "/http:vmagent:8429/proxy/api/v1/targets") {
		fmt.Fprint(w, `{"data":{"activeTargets":[{"labels":{"job":"cadvisor","instance":"n1:10250"},"lastError":"x509 error"}]}}`)
		return true
	}
	return false
}

func monitorConn(t *testing.T, m *monitorMock) (connection, *httptest.Server) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(m.handler))
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	return connection{Server: server.URL, Token: "test-token", CA: ca}, server
}

func TestMonitorScrapeConfig(t *testing.T) {
	var config object
	if err := yaml.Unmarshal([]byte(scrapeConfigFor()), &config); err != nil || len(arr(config["scrape_configs"])) != 6 {
		t.Fatal("scrape config", err)
	}
	strict := scrapeConfigFor()
	if strings.Contains(strict, "insecure_skip_verify") {
		t.Fatal("默认配置不允许关闭 TLS 校验")
	}
	for _, job := range []string{"vmagent", "kube-state-metrics", "node-exporter", "cadvisor", "kubelet-volumes", "cilium-hubble"} {
		if !strings.Contains(strict, "job_name: "+job) {
			t.Fatal("缺少采集任务", job)
		}
	}
	if !strings.Contains(strict, "kubelet_volume_stats_(capacity_bytes|used_bytes|available_bytes|inodes|inodes_used|inodes_free)") {
		t.Fatal("缺少 PVC 容量统计指标保留规则")
	}
	for _, want := range []string{"role: endpoints", "regex: hubble-metrics", `regex: "hubble_.*"`} {
		if !strings.Contains(strict, want) {
			t.Fatal("缺少 Hubble 指标抓取配置", want)
		}
	}
	plan := monitorResources("ssd", "test-cluster")
	if len(plan) != 35 {
		t.Fatalf("套件资源数量应为 35，实际 %d", len(plan))
	}
	var nodeExporter, adapter, vmagentRole, vmagentDeploy object
	names := map[string]bool{}
	for _, r := range plan {
		kind, meta := str(r.body["kind"]), obj(r.body["metadata"])
		name := str(meta["name"])
		names[kind+"/"+name] = true
		if kind == "DaemonSet" && name == "node-exporter" {
			nodeExporter = r.body
		}
		if kind == "Deployment" && name == "notify-adapter" {
			adapter = r.body
		}
		if kind == "ClusterRole" && name == "infra-ops-addons-vmagent" {
			vmagentRole = r.body
		}
		if kind == "Deployment" && name == "vmagent" {
			vmagentDeploy = r.body
		}
	}
	if vmagentRole == nil || vmagentDeploy == nil {
		t.Fatal("缺少 vmagent 角色或部署定义")
	}
	roleRaw, _ := json.Marshal(vmagentRole)
	roleText := string(roleRaw)
	for _, want := range []string{"endpoints", "services"} {
		if !strings.Contains(roleText, want) {
			t.Fatal("vmagent ClusterRole 缺少权限", want)
		}
	}
	deployRaw, _ := json.Marshal(vmagentDeploy)
	if !strings.Contains(string(deployRaw), "infra-ops.io/scrape-config") {
		t.Fatal("vmagent Pod 模板缺少抓取配置指纹，升级 scrape 后不会滚动更新")
	}
	for _, required := range []string{
		"Deployment/vmsingle", "Deployment/kube-state-metrics", "Deployment/vmagent", "Deployment/vmalert",
		"Deployment/alertmanager", "Deployment/notify-adapter", "Deployment/cert-prober", "DaemonSet/node-exporter",
		"PersistentVolumeClaim/vm-data", "PersistentVolumeClaim/alertmanager-data", "PersistentVolumeClaim/notify-adapter-data",
		"ConfigMap/scrape", "ConfigMap/alert-rules", "ConfigMap/alertmanager-config", "Secret/notify-channels",
		"ClusterRole/infra-ops-addons-vmagent", "ClusterRole/infra-ops-addons-cert-prober",
	} {
		if !names[required] {
			t.Fatal("缺少资源", required)
		}
	}
	if nodeExporter == nil || adapter == nil {
		t.Fatal("缺少关键组件定义")
	}
	rawNode, _ := json.Marshal(nodeExporter)
	if strings.Contains(string(rawNode), "--no-collector.filesystem") {
		t.Fatal("node-exporter 不应再关闭 filesystem 采集")
	}
	for _, want := range []string{`--path.rootfs=/host/root`, `"path":"/"`, `"mountPath":"/host/root"`} {
		if !strings.Contains(string(rawNode), want) {
			t.Fatalf("node-exporter 缺少宿主机挂载配置 %s: %s", want, rawNode)
		}
	}
	if !strings.Contains(string(rawNode), `"readOnly":true`) {
		t.Fatal("宿主机挂载必须只读")
	}
	rawAdapter, _ := json.Marshal(adapter)
	for _, want := range []string{`/config/secret`, `CHANNELS_FILE`, `/config/secret/channels.json`, `"/app"`} {
		if !strings.Contains(string(rawAdapter), want) {
			t.Fatalf("notify-adapter 配置缺失 %s: %s", want, rawAdapter)
		}
	}
	if strings.Contains(string(rawAdapter), `"subPath":"channels.json"`) {
		t.Fatal("通知渠道 Secret 必须以目录挂载，避免 subPath 无法热更新")
	}
	for _, r := range plan {
		if meta := obj(r.body["metadata"]); meta["namespace"] != nil && meta["namespace"] != monitorNS {
			t.Fatal("资源越出专用命名空间")
		}
	}
}

func TestMonitorSuiteLifecycle(t *testing.T) {
	mock := newMonitorMock()
	mock.failOnce = true
	v, server := monitorConn(t, mock)
	defer server.Close()
	ctx := context.Background()

	if path, _, err := v.vmSource(ctx); path != "" || err != nil {
		t.Fatal("未安装时不应发现服务", path, err)
	}
	plan, err := v.applyMonitor(ctx, "ssd", true)
	if err != nil || len(plan) != 35 || len(mock.objects) != 0 {
		t.Fatalf("预检失败：%v %v %d", err, len(plan), len(mock.objects))
	}
	for _, row := range plan {
		if !strings.HasPrefix(row, "待创建") && !strings.HasPrefix(row, "预检通过") {
			t.Fatalf("预检返回异常行：%s", row)
		}
	}

	if _, err := v.applyMonitor(ctx, "ssd", false); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("应保留首个失败信息：%v", err)
	}
	// 重新执行补装应成功（会跳过已创建资源并补齐剩余资源）
	if _, err := v.applyMonitor(ctx, "ssd", false); err != nil {
		t.Fatal(err)
	}
	if len(mock.objects) != 35 {
		t.Fatalf("实际创建资源数 %d", len(mock.objects))
	}
	path, _, err := v.vmSource(ctx)
	if err != nil || path == "" {
		t.Fatal("安装后应发现服务", path, err)
	}

	if _, err := v.applyMonitorImages(ctx, "ssd", false, map[string]string{"vmagent": "invalid image"}); err == nil {
		t.Fatal("非法镜像地址应被拒绝")
	}
	images := map[string]string{"vmsingle": "hub.local:5000/vm/single:v1"}
	if _, err := v.applyMonitorImages(ctx, "ssd", false, images); err != nil {
		t.Fatal(err)
	}
	current, err := v.monitorImages(ctx)
	if err != nil || len(current.([]object)) != 8 {
		t.Fatal(current, err)
	}
	if current.([]object)[0]["previous"] != images["vmsingle"] || current.([]object)[0]["image"] != images["vmsingle"] {
		t.Fatal(current.([]object)[0])
	}
	// 已安装 PVC 存储类不一致必须拒绝，避免覆盖/迁移数据卷
	if _, err := v.applyMonitorImages(ctx, "other-sc", true, nil); err == nil || !strings.Contains(err.Error(), "存储类") {
		t.Fatalf("存储类冲突未阻止：%v", err)
	}

	// 升级（同清单）应全部保留且资源数不减少
	plan, err = v.applyMonitor(ctx, "ssd", true)
	if err != nil || len(plan) != 35 || len(mock.objects) != 35 {
		t.Fatal(plan, err, len(mock.objects))
	}
	kept := 0
	for _, row := range plan {
		if strings.HasPrefix(row, "保留") {
			kept++
		}
	}
	if kept < 10 {
		t.Fatal("升级预检应保留 PVC/Secret/规则 ConfigMap 等资源", plan)
	}

	// 报告：NaN 必须被过滤、抓取错误需附带、SSE 报告需要带活跃告警与静默摘要
	mock.alerts = `[{"fingerprint":"fp1","labels":{"alertname":"NodeCPUHigh","severity":"warning","rule_id":"nodecpu","rule_name":"节点 CPU 使用率过高","node":"n1"},"annotations":{"value":"95.5","threshold":"> 85%","summary":"节点 CPU 使用率过高"},"startsAt":"2026-12-18T00:00:00Z","endsAt":"0001-01-01T00:00:00Z","status":{"state":"active","silencedBy":[],"inhibitedBy":[]}}]`
	mock.failProbe = true
	broken, err := v.streamReport(ctx, "targets", "test-targets", "", "")
	if err != nil || !strings.Contains(str(broken["healthError"]), "504") || broken["targets"] == nil {
		t.Fatal("health failure isolation", broken, err)
	}
	mock.queries = nil
	nsReport, err := v.streamReport(ctx, "namespaces", "test-ns-"+server.URL, "", "demo")
	if err != nil || nsReport["metrics"] == nil || nsReport["healthError"] != nil {
		t.Fatal("namespace blocked", nsReport, err)
	}
	if len(mock.queries) != 2 {
		t.Fatal("expected two scoped queries", len(mock.queries))
	}
	for _, q := range mock.queries {
		if !strings.Contains(q, `namespace="demo"`) || strings.Contains(q, `"probe"`) {
			t.Fatal("unexpected global query", q)
		}
	}
	mock.failProbe = false
	cacheSet("test-stream-nodes", object{"nodes": []string{"node-a"}})
	scoped, err := v.streamReport(ctx, "nodes", "test-stream-nodes", "", "")
	if err != nil || scoped["view"] != "nodes" || scoped["metrics"] == nil || scoped["dashboard"] != nil || scoped["silences"] != nil {
		t.Fatal("节点推送范围错误", scoped, err)
	}
	alertsOnly, err := v.streamReport(ctx, "alerts", "test-stream-alerts", "", "")
	if err != nil || alertsOnly["metrics"] != nil || alertsOnly["activeAlerts"] == nil {
		t.Fatal("告警推送范围错误", alertsOnly, err)
	}
	report, err := v.monitorReport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report["podCount"] != float64(52) || report["nodes"] != float64(2) {
		t.Fatal("节点/Pod 计数错误", report)
	}
	if report["samples"].(map[string]int64)["up"] != 123 {
		t.Fatal("样本时间错误", report["samples"])
	}
	targets := report["targets"].([]object)
	if len(targets) != 1 || targets[0]["ok"] != false || targets[0]["error"] != "x509 error" {
		t.Fatal("目标错误未附带", targets)
	}
	panels := report["dashboard"].(map[string][]object)
	if len(panels["ready"]) != 1 || panels["ready"][0]["value"] != float64(0) || len(panels["cpu"]) != 0 {
		t.Fatal("NaN 应被过滤且 0 必须保留", panels)
	}
	if counts := report["alertCounts"].(object); counts["total"] != 1 || counts["warning"] != 1 {
		t.Fatal("报告应包含活跃告警摘要", report["alertCounts"])
	}
	if len(report["activeAlerts"].([]object)) != 1 {
		t.Fatal("报告应包含活跃告警列表")
	}

	// 非受管同名服务必须阻止接入与卸载
	mock.mu.Lock()
	svcKey := "/api/v1/namespaces/" + monitorNS + "/services/vmsingle"
	obj(obj(mock.objects[svcKey])["metadata"])["labels"] = object{"app.kubernetes.io/managed-by": "external"}
	mock.mu.Unlock()
	if path, _, err := v.vmSource(ctx); path != "" || err == nil {
		t.Fatal("非受管服务被接受")
	}
	if _, err := v.removeMonitor(ctx, uninstallRequest{Preview: true}); err == nil || len(mock.objects) != 35 {
		t.Fatal("非受管服务不应进入卸载范围")
	}
	mock.mu.Lock()
	obj(obj(mock.objects[svcKey])["metadata"])["labels"] = object{"app.kubernetes.io/managed-by": "infra-ops"}
	mock.mu.Unlock()

	// 卸载：预检返回完整列表、绑定对象身份、冲突需重新预检
	preview, err := v.removeMonitor(ctx, uninstallRequest{Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	names := preview["names"].([]string)
	if len(names) != 35 || len(mock.objects) != 35 {
		t.Fatalf("卸载预检数量 %d，对象 %d", len(names), len(mock.objects))
	}
	last := names[len(names)-1]
	if last != "Namespace/"+monitorNS {
		t.Fatalf("命名空间应最后删除，实际 %s", last)
	}
	input := uninstallRequest{Plan: str(preview["plan"]), Confirm: monitorNS}
	mock.mu.Lock()
	obj(obj(mock.objects["/api/v1/namespaces/"+monitorNS+"/configmaps/scrape"])["metadata"])["uid"] = "replacement"
	// 修改 UID 后预检仍能通过，但旧确认 token 必须失效；先把资源版本/UID 还原以验证 token 不匹配
	mock.mu.Unlock()
	if _, err := v.removeMonitor(ctx, input); err == nil || len(mock.objects) != 35 {
		t.Fatal("过期确认应被拒绝")
	}
	mock.mu.Lock()
	obj(obj(mock.objects["/api/v1/namespaces/"+monitorNS+"/configmaps/scrape"])["metadata"])["uid"] = "/api/v1/namespaces/infra-ops-addons/configmaps/scrape"
	mock.mu.Unlock()
	preview, err = v.removeMonitor(ctx, uninstallRequest{Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	input.Plan = str(preview["plan"])
	if _, err := v.removeMonitor(ctx, input); err != nil || len(mock.objects) != 0 {
		t.Fatal("卸载失败", err, len(mock.objects))
	}
}

func TestMonitorPullSecretsAndTLS(t *testing.T) {
	opts := monitorApplyOptions{RegistryServer: "registry.local", RegistryUsername: "u", RegistryPassword: "p"}
	if err := normalizePullSecretOptions(&opts); err != nil {
		t.Fatal(err)
	}
	if opts.PullSecretName != "registry-pull-secret" || len(opts.ImagePullSecrets) != 1 || opts.ImagePullSecrets[0] != "registry-pull-secret" {
		t.Fatalf("默认拉取凭证名称异常：%+v", opts)
	}
	bad := monitorApplyOptions{RegistryServer: "registry.local"}
	if err := normalizePullSecretOptions(&bad); err == nil {
		t.Fatal("缺少用户名/密码应报错")
	}
	badSecret := monitorApplyOptions{ImagePullSecrets: []string{"INVALID_NAME"}, PullSecretName: "Bad"}
	if err := normalizePullSecretOptions(&badSecret); err == nil {
		t.Fatal("非法 Secret 名称应报错")
	}
	ref := monitorApplyOptions{PullSecretName: "existing-cred"}
	if err := normalizePullSecretOptions(&ref); err != nil || ref.PullSecretName != "" || len(ref.ImagePullSecrets) != 1 || ref.ImagePullSecrets[0] != "existing-cred" {
		t.Fatalf("仅填名称应按已有 Secret 引用处理：%+v %v", ref, err)
	}
	dup := monitorApplyOptions{ImagePullSecrets: []string{"a", "a", " b "}}
	if err := normalizePullSecretOptions(&dup); err != nil || len(dup.ImagePullSecrets) != 2 {
		t.Fatalf("拉取 Secret 去重失败：%+v %v", dup, err)
	}

	mock := newMonitorMock()
	v, server := monitorConn(t, mock)
	defer server.Close()
	ctx := context.Background()
	opts.PullSecretName = ""
	opts.ImagePullSecrets = nil
	if err := normalizePullSecretOptions(&opts); err != nil {
		t.Fatal(err)
	}
	opts.StorageClass = "ssd"
	opts.ClusterName = "私有集群"
	if _, err := v.applyMonitorSuite(ctx, opts); err != nil {
		t.Fatal(err)
	}
	// 35 个基础资源 + 1 个拉取凭证 Secret
	if len(mock.objects) != 36 {
		t.Fatalf("带拉取凭证的资源数 %d", len(mock.objects))
	}
	secret := mock.objects["/api/v1/namespaces/"+monitorNS+"/secrets/registry-pull-secret"]
	if secret == nil || secret["type"] != "kubernetes.io/dockerconfigjson" {
		t.Fatal("未创建 kubernetes.io/dockerconfigjson Secret")
	}
	encoded := str(obj(secret["data"])[".dockerconfigjson"])
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Auths map[string]struct {
			Username, Password, Auth string
		} `json:"auths"`
	}
	if json.Unmarshal(raw, &cfg) != nil || cfg.Auths["registry.local"].Username != "u" || cfg.Auths["registry.local"].Password != "p" {
		t.Fatalf("拉取凭证内容错误：%s", raw)
	}
	for _, x := range mock.objects {
		if k := str(x["kind"]); k == "Deployment" || k == "DaemonSet" {
			pod := obj(obj(obj(x["spec"])["template"])["spec"])
			refs := arr(pod["imagePullSecrets"])
			if len(refs) != 1 || str(obj(refs[0])["name"]) != "registry-pull-secret" {
				t.Fatalf("%s 未引用 imagePullSecrets: %v", str(obj(x["metadata"])["name"]), pod["imagePullSecrets"])
			}
		}
	}
	// 跳过 TLS 校验需要显式标记且必须进入 scrape 配置；默认任务仍保持校验
	scrape := obj(obj(obj(mock.objects["/api/v1/namespaces/"+monitorNS+"/configmaps/scrape"])["data"])["scrape.yml"])
	if scrape == nil {
		// data 为 map[string]any
		data := obj(mock.objects["/api/v1/namespaces/"+monitorNS+"/configmaps/scrape"]["data"])
		if strings.Contains(str(data["scrape.yml"]), "insecure_skip_verify") {
			t.Fatal("禁止跳过 Kubelet TLS 证书校验")
		}
	}
	// 升级时 Secret/PVC/规则配置必须保留旧值与旧内容
	oldSecretData := mock.objects["/api/v1/namespaces/"+monitorNS+"/secrets/registry-pull-secret"]
	oldPVC := mock.objects["/api/v1/namespaces/"+monitorNS+"/persistentvolumeclaims/vm-data"]
	oldRules := mock.objects[rulesConfigMapPath]
	obj(obj(oldPVC["metadata"]))["annotations"] = object{"infra-ops.io/manifest": "old-manifest"}
	obj(obj(oldRules["metadata"]))["annotations"] = object{"infra-ops.io/manifest": "old-rules"}
	opts.ImagePullSecrets = []string{"registry-pull-secret"}
	if _, err := v.applyMonitorSuite(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if mustJSON(mock.objects["/api/v1/namespaces/"+monitorNS+"/persistentvolumeclaims/vm-data"]) != mustJSON(oldPVC) {
		t.Fatal("升级不应重建/覆盖已有 PVC")
	}
	if mustJSON(mock.objects[rulesConfigMapPath]) != mustJSON(oldRules) {
		t.Fatal("升级不应覆盖已有告警规则 ConfigMap")
	}
	if mustJSON(mock.objects["/api/v1/namespaces/"+monitorNS+"/secrets/registry-pull-secret"]) != mustJSON(oldSecretData) {
		t.Fatal("升级不应覆盖已有 Secret")
	}
	info, err := v.suiteInfo(ctx)
	if err != nil || info["installed"] != true || info["skipKubeletTLS"] != false || info["storageClass"] != "ssd" {
		t.Fatalf("suiteInfo 异常：%v %v", info, err)
	}
	if refs := info["imagePullSecrets"].([]string); len(refs) != 1 || refs[0] != "registry-pull-secret" {
		t.Fatalf("suiteInfo 未返回 imagePullSecrets：%v", info["imagePullSecrets"])
	}
}

func TestNamespaceMonitoring(t *testing.T) {
	point := func(ns, phase string, value float64) vmPoint {
		return vmPoint{Metric: map[string]string{"namespace": ns, "pod": "web", "phase": phase}, Value: value, Valid: true}
	}
	rows := namespacePods(map[string][]vmPoint{
		"phase":  {point("a", "Running", 1), point("b", "Running", 1), point("c", "Succeeded", 1)},
		"cpu":    {point("a", "", 0), point("c", "", 42), point("old", "", 30)},
		"memory": {point("b", "", 8)},
	})
	if len(rows) != 3 || rows[0]["cpu"] != float64(0) || rows[1]["cpu"] != nil || rows[1]["memory"] != float64(8) || rows[2]["cpu"] != nil {
		t.Fatal(rows)
	}
}

func TestNamespaceResourceIsolation(t *testing.T) {
	p := func(ns, name string, value float64) vmPoint {
		return vmPoint{Metric: map[string]string{"namespace": ns, "resourcequota": name, "resource": "requests.cpu"}, Valid: true, Value: value}
	}
	rows := namespaceResources(map[string][]vmPoint{"quotaHard": {p("one", "a", 4), p("one", "b", 3), p("two", "a", 8)}, "quotaUsed": {p("one", "a", 0)}})
	if len(rows) != 3 || rows[0]["used"] != float64(0) || rows[1]["used"] != nil || rows[2]["hard"] != float64(8) {
		t.Fatal(rows)
	}
	var v connection
	if _, err := v.monitorMetrics(context.Background(), "", "namespaces", nil); err == nil {
		t.Fatal("missing namespace accepted")
	}
}
