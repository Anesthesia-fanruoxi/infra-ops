package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestImageMigrationCatalogMatchesSuite(t *testing.T) {
	catalog := monitorImageCatalog()
	var rows [][2]string
	for _, r := range monitorResources("", defaultClusterName) {
		if c := monitorContainer(r); c != nil {
			rows = append(rows, [2]string{str(c["name"]), str(c["image"])})
		}
	}
	if len(catalog) != len(rows) {
		t.Fatalf("迁移目录 %d 项，套件组件 %d 项", len(catalog), len(rows))
	}
	seen := map[string]bool{}
	for i, spec := range catalog {
		if seen[spec.Name] {
			t.Fatalf("迁移目录组件重复：%s", spec.Name)
		}
		seen[spec.Name] = true
		if spec.Name != rows[i][0] || spec.DefaultImage != rows[i][1] {
			t.Fatalf("迁移目录与套件默认镜像不一致：%s / %s，套件为 %s / %s", spec.Name, spec.DefaultImage, rows[i][0], rows[i][1])
		}
		if _, _, _, _, err := parseMonitorImageReference(spec.DefaultImage); err != nil {
			t.Fatalf("默认镜像解析失败：%v", err)
		}
	}
}

func TestNormalizePrivateRegistry(t *testing.T) {
	valid := map[string]string{
		"registry.example.com":                       "registry.example.com",
		"registry.example.com:5000/infra-ops":        "registry.example.com:5000/infra-ops",
		" https://Registry.Example.com/team/infra/ ": "registry.example.com/team/infra",
		"http://localhost:5000":                      "localhost:5000",
		"10.0.0.8:5000/monitor":                      "10.0.0.8:5000/monitor",
	}
	for in, want := range valid {
		got, err := normalizePrivateRegistry(in)
		if err != nil || got != want {
			t.Fatalf("normalize(%q)=%q err=%v，期望 %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "https://", "registry.example.com:70000", "registry.example.com:abc",
		"registry.example.com/Team", "registry.example.com/team//infra", "registry.example.com/-bad",
		"user:pass@registry.example.com", "registry.example.com/a?b=1", "registry.example.com/a#b",
		"ftp://registry.example.com/team", "registry.example.com/team/项",
	} {
		if _, err := normalizePrivateRegistry(in); err == nil {
			t.Fatalf("非法私仓地址应被拒绝：%q", in)
		}
	}
}

func TestSelectSuitableMonitorTag(t *testing.T) {
	semver := func(major, minor int) monitorVersionPolicy {
		return monitorVersionPolicy{Kind: "semver", Major: major, Minor: minor}
	}
	cases := []struct {
		name   string
		tags   []string
		policy monitorVersionPolicy
		want   string
		ok     bool
	}{
		{"v1稳定版", []string{"latest", "v1.160.0-rc1", "v1.2.3", "v1.10.0", "v2.0.0", "v1.9.9"}, semver(1, -1), "v1.10.0", true},
		{"锁定次版本", []string{"v0.28.1", "v0.29.0"}, semver(0, 28), "v0.28.1", true},
		{"v0最新稳定", []string{"v0.28.1", "v0.35.1", "v1.0.0", "v0.36.0-beta1"}, semver(0, -1), "v0.35.1", true},
		{"无兼容稳定版", []string{"v3.0.0", "latest", "v2.1.0-rc1"}, semver(2, -1), "", false},
		{"Python Alpine", []string{"3.15-alpine", "3.15.2-alpine3.25", "3.15.3-alpine3.25", "3.16.0a3-alpine3.25", "3.15.3-alpine3.25-slim"}, monitorVersionPolicy{Kind: "python-alpine", Major: 3, Minor: 15}, "3.15.3-alpine3.25", true},
		{"Python无匹配", []string{"3.16.0a3-alpine3.25"}, monitorVersionPolicy{Kind: "python-alpine", Major: 3, Minor: 15}, "", false},
	}
	for _, c := range cases {
		got, ok := selectSuitableMonitorTag(c.tags, c.policy)
		if got != c.want || ok != c.ok {
			t.Fatalf("%s: got=%q ok=%v，期望 %q / %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func migrationTestFetcher(failing map[string]error, overrides map[string][]string) (func(context.Context, string, string) ([]string, error), *map[string]int) {
	calls := map[string]int{}
	var mu sync.Mutex
	fetch := func(_ context.Context, host, repo string) ([]string, error) {
		key := host + "/" + repo
		mu.Lock()
		calls[key]++
		mu.Unlock()
		if err := failing[key]; err != nil {
			return nil, err
		}
		if tags, ok := overrides[key]; ok {
			return tags, nil
		}
		switch key {
		case "docker.io/victoriametrics/victoria-metrics", "docker.io/victoriametrics/vmagent", "docker.io/victoriametrics/vmalert":
			return []string{"latest", "v1.160.0-rc1", "v1.159.0", "v1.158.0"}, nil
		case "registry.k8s.io/kube-state-metrics/kube-state-metrics":
			return []string{"v2.15.0", "v2.21.0", "v2.21.0-rc1", "v3.0.0"}, nil
		case "quay.io/prometheus/node-exporter":
			return []string{"v1.9.1", "v1.13.1", "v1.14.0-rc1"}, nil
		case "quay.io/prometheus/alertmanager":
			return []string{"v0.28.1", "v0.35.1", "v1.0.0"}, nil
		case "docker.io/library/python":
			return []string{"3.15-alpine", "3.15.2-alpine3.25", "3.15.3-alpine3.25", "3.16.0a3-alpine3.25"}, nil
		default:
			return nil, fmt.Errorf("unexpected upstream %s", key)
		}
	}
	return fetch, &calls
}

func TestBuildMonitorImageMigration(t *testing.T) {
	fetch, calls := migrationTestFetcher(nil, nil)
	res, err := buildMonitorImageMigration(context.Background(), " https://registry.example.com/infra-ops/ ", fetch)
	if err != nil {
		t.Fatal(err)
	}
	if res["registry"] != "registry.example.com/infra-ops" || len(res["warnings"].([]string)) != 0 {
		t.Fatalf("结果元数据错误：%+v", res)
	}
	if (*calls)["docker.io/library/python"] != 1 {
		t.Fatalf("共享 Python 镜像应只检索一次：%+v", *calls)
	}
	items := res["items"].([]object)
	if len(items) != len(monitorImageCatalog()) {
		t.Fatalf("迁移镜像数量错误：%d", len(items))
	}
	byName := map[string]object{}
	for _, it := range items {
		byName[str(it["name"])] = it
	}
	expect := map[string][3]string{
		"vmsingle":           {"victoriametrics/victoria-metrics:v1.159.0", "registry.example.com/infra-ops/victoria-metrics:v1.159.0", "v1.159.0"},
		"kube-state-metrics": {"registry.k8s.io/kube-state-metrics/kube-state-metrics:v2.21.0", "registry.example.com/infra-ops/kube-state-metrics:v2.21.0", "v2.21.0"},
		"node-exporter":      {"quay.io/prometheus/node-exporter:v1.13.1", "registry.example.com/infra-ops/node-exporter:v1.13.1", "v1.13.1"},
		"vmagent":            {"victoriametrics/vmagent:v1.159.0", "registry.example.com/infra-ops/vmagent:v1.159.0", "v1.159.0"},
		"vmalert":            {"victoriametrics/vmalert:v1.159.0", "registry.example.com/infra-ops/vmalert:v1.159.0", "v1.159.0"},
		"alertmanager":       {"quay.io/prometheus/alertmanager:v0.35.1", "registry.example.com/infra-ops/alertmanager:v0.35.1", "v0.35.1"},
		"notify-adapter":     {"python:3.15.3-alpine3.25", "registry.example.com/infra-ops/python:3.15.3-alpine3.25", "3.15.3-alpine3.25"},
		"cert-prober":        {"python:3.15.3-alpine3.25", "registry.example.com/infra-ops/python:3.15.3-alpine3.25", "3.15.3-alpine3.25"},
	}
	for name, want := range expect {
		it := byName[name]
		if it == nil || it["source"] != want[0] || it["target"] != want[1] || it["version"] != want[2] || it["resolved"] != true {
			t.Fatalf("%s 迁移映射错误：%+v", name, it)
		}
	}
	configJSON := res["configJSON"].(string)
	var cfg struct {
		Version  int               `json:"version"`
		Registry string            `json:"registry"`
		Images   map[string]string `json:"images"`
	}
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		t.Fatalf("configJSON 不是合法 JSON：%v\n%s", err, configJSON)
	}
	if cfg.Version != 1 || cfg.Registry != "registry.example.com/infra-ops" || len(cfg.Images) != len(expect) {
		t.Fatalf("镜像配置结构错误：%+v", cfg)
	}
	for name, want := range expect {
		if cfg.Images[name] != want[1] {
			t.Fatalf("配置 %s=%q，期望 %q", name, cfg.Images[name], want[1])
		}
	}
	if strings.Contains(configJSON, "storage") || strings.Contains(configJSON, "password") {
		t.Fatalf("JSON 不应包含存储或凭据字段：%s", configJSON)
	}
	prompt := res["prompt"].(string)
	for _, want := range []string{
		"registry.example.com/infra-ops", "docker pull", "docker tag", "docker push", "docker login",
		"本地已存在", "无需拉取", "跳过 pull", "检索私有仓库", "docker manifest inspect", "本机已有凭据",
		"多线程", "并发", "xargs -P", "默认并发 4",
		"版本兼容范围", "最终输出 JSON", "`victoriametrics/victoria-metrics:v1.159.0`",
		"`registry.example.com/infra-ops/kube-state-metrics:v2.21.0`", "不要重新索取、记录、回显或写入任何用户名、密码、令牌",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("提示词缺少 %q", want)
		}
	}
	if strings.Contains(prompt, "未能从上游仓库检索") {
		t.Fatal("全部检索成功时提示词不应包含回退警告")
	}
	// Python 源镜像与目标镜像复用同一任务，不应在并发清单里重复
	if strings.Count(prompt, "python:3.15.3-alpine3.25\tregistry.example.com/infra-ops/python:3.15.3-alpine3.25") != 1 {
		t.Fatalf("共享镜像任务重复：\n%s", prompt)
	}
}

func TestBuildMonitorImageMigrationFallbackAndErrors(t *testing.T) {
	fetch, _ := migrationTestFetcher(
		map[string]error{"quay.io/prometheus/node-exporter": errors.New("timeout")},
		map[string][]string{"registry.k8s.io/kube-state-metrics/kube-state-metrics": {"v3.0.0", "latest"}},
	)
	res, err := buildMonitorImageMigration(context.Background(), "registry.example.com", fetch)
	if err != nil {
		t.Fatal(err)
	}
	items := res["items"].([]object)
	byName := map[string]object{}
	for _, it := range items {
		byName[str(it["name"])] = it
	}
	if it := byName["node-exporter"]; it["resolved"] != false || it["source"] != "quay.io/prometheus/node-exporter:v1.9.1" || it["target"] != "registry.example.com/node-exporter:v1.9.1" {
		t.Fatalf("上游失败回退错误：%+v", it)
	}
	if it := byName["kube-state-metrics"]; it["resolved"] != false || it["target"] != "registry.example.com/kube-state-metrics:v2.15.0" {
		t.Fatalf("无兼容版本回退错误：%+v", it)
	}
	warnings := res["warnings"].([]string)
	joined := strings.Join(warnings, " | ")
	if len(warnings) != 2 || !strings.Contains(joined, "node-exporter") || !strings.Contains(joined, "kube-state-metrics") {
		t.Fatalf("警告缺失：%+v", warnings)
	}
	prompt := res["prompt"].(string)
	if !strings.Contains(prompt, "上游版本检索说明") || !strings.Contains(prompt, "使用内置兼容版本 quay.io/prometheus/node-exporter:v1.9.1") || !strings.Contains(prompt, "内置兼容版本（上游检索失败）") {
		t.Fatalf("提示词缺少回退说明")
	}
	for _, bad := range []string{"", "https://", "registry.example.com/Team", "user:pass@registry.example.com"} {
		if _, err := buildMonitorImageMigration(context.Background(), bad, fetch); err == nil {
			t.Fatalf("非法私仓地址应报错：%q", bad)
		}
	}
}

func TestFetchMonitorUpstreamTags(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/repositories/victoriametrics/victoria-metrics/tags":
			if r.URL.Query().Get("page_size") == "" {
				t.Error("Docker Hub 查询缺少分页参数")
			}
			fmt.Fprint(w, `{"results":[{"name":"v1.159.0"},{"name":"latest"}]}`)
		case "/v2/repositories/victoriametrics/vmagent/tags":
			w.WriteHeader(500)
			fmt.Fprint(w, `{"message":"blocked"}`)
		case "/v2/repositories/library/python/tags":
			w.WriteHeader(500)
			fmt.Fprint(w, `{"message":"blocked"}`)
		case "/repos/docker-library/official-images/contents/library/python":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "Maintainers: test\n\nTags: 3.15.3-alpine3.25, 3.15-alpine, 3-alpine\nDirectory: 3.15/alpine3.25\n")
		case "/api/v1/repository/prometheus/alertmanager/tag/":
			fmt.Fprint(w, `{"tags":[{"name":"v0.35.1"},{"name":"main"}]}`)
		case "/v2/kube-state-metrics/kube-state-metrics/tags/list":
			fmt.Fprint(w, `{"name":"kube-state-metrics/kube-state-metrics","tags":["v2.21.0"]}`)
		case "/repos/VictoriaMetrics/VictoriaMetrics/releases/latest":
			fmt.Fprint(w, `{"tag_name":"v1.158.0"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	oldEP := monitorMigrationEP
	oldClient := monitorMigrationClient
	monitorMigrationEP = monitorMigrationEndpoints{DockerHub: server.URL, Quay: server.URL, RegistryK8s: server.URL, GitHub: server.URL}
	monitorMigrationClient = &http.Client{}
	defer func() {
		monitorMigrationEP = oldEP
		monitorMigrationClient = oldClient
	}()
	ctx := context.Background()
	if tags, err := fetchMonitorUpstreamTags(ctx, "docker.io", "victoriametrics/victoria-metrics"); err != nil || len(tags) != 2 || tags[0] != "v1.159.0" {
		t.Fatalf("Docker Hub 标签解析错误：%v %v", tags, err)
	}
	if tags, err := fetchMonitorUpstreamTags(ctx, "quay.io", "prometheus/alertmanager"); err != nil || len(tags) != 2 || tags[0] != "v0.35.1" {
		t.Fatalf("Quay 标签解析错误：%v %v", tags, err)
	}
	if tags, err := fetchMonitorUpstreamTags(ctx, "registry.k8s.io", "kube-state-metrics/kube-state-metrics"); err != nil || len(tags) != 1 || tags[0] != "v2.21.0" {
		t.Fatalf("registry.k8s.io 标签解析错误：%v %v", tags, err)
	}
	// 上游注册表失败时回退 GitHub Release
	if tags, err := fetchMonitorUpstreamTags(ctx, "docker.io", "victoriametrics/vmagent"); err != nil || len(tags) != 1 || tags[0] != "v1.158.0" {
		t.Fatalf("GitHub Release 回退错误：%v %v", tags, err)
	}
	// Docker Hub 不可达时，官方 Python 镜像回退 docker-library/official-images 标签清单
	if tags, err := fetchMonitorUpstreamTags(ctx, "docker.io", "library/python"); err != nil || len(tags) != 3 || tags[0] != "3.15.3-alpine3.25" {
		t.Fatalf("官方镜像清单回退错误：%v %v", tags, err)
	}
}
