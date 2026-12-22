package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type monitorVersionPolicy struct {
	Kind  string
	Major int
	Minor int
}

type monitorImageSpec struct {
	Name         string
	DefaultImage string
	Policy       monitorVersionPolicy
}

// monitorImageCatalog 是套件迁移清单的单一来源；每个组件都带有默认镜像与上游兼容范围。
func monitorImageCatalog() []monitorImageSpec {
	return []monitorImageSpec{
		{Name: "vmsingle", DefaultImage: "victoriametrics/victoria-metrics:v1.158.0", Policy: monitorVersionPolicy{Kind: "semver", Major: 1, Minor: -1}},
		{Name: "kube-state-metrics", DefaultImage: "registry.k8s.io/kube-state-metrics/kube-state-metrics:v2.15.0", Policy: monitorVersionPolicy{Kind: "semver", Major: 2, Minor: -1}},
		{Name: "node-exporter", DefaultImage: "quay.io/prometheus/node-exporter:v1.9.1", Policy: monitorVersionPolicy{Kind: "semver", Major: 1, Minor: -1}},
		{Name: "vmagent", DefaultImage: "victoriametrics/vmagent:v1.158.0", Policy: monitorVersionPolicy{Kind: "semver", Major: 1, Minor: -1}},
		{Name: "vmalert", DefaultImage: "victoriametrics/vmalert:v1.158.0", Policy: monitorVersionPolicy{Kind: "semver", Major: 1, Minor: -1}},
		{Name: "alertmanager", DefaultImage: "quay.io/prometheus/alertmanager:v0.28.1", Policy: monitorVersionPolicy{Kind: "semver", Major: 0, Minor: -1}},
		{Name: "notify-adapter", DefaultImage: "python:3.15-alpine", Policy: monitorVersionPolicy{Kind: "python-alpine", Major: 3, Minor: 15}},
		{Name: "cert-prober", DefaultImage: "python:3.15-alpine", Policy: monitorVersionPolicy{Kind: "python-alpine", Major: 3, Minor: 15}},
	}
}

type monitorMigrationEndpoints struct {
	DockerHub   string
	Quay        string
	RegistryK8s string
	GitHub      string
}

var monitorMigrationEP = monitorMigrationEndpoints{
	DockerHub:   "https://hub.docker.com",
	Quay:        "https://quay.io",
	RegistryK8s: "https://registry.k8s.io",
	GitHub:      "https://api.github.com",
}

var monitorOfficialImagesRepos = map[string]string{
	"library/python": "python",
}

var monitorMigrationClient = &http.Client{Timeout: 6 * time.Second}

var monitorGitHubRepos = map[string]string{
	"victoriametrics/victoria-metrics":      "VictoriaMetrics/VictoriaMetrics",
	"victoriametrics/vmagent":               "VictoriaMetrics/VictoriaMetrics",
	"victoriametrics/vmalert":               "VictoriaMetrics/VictoriaMetrics",
	"kube-state-metrics/kube-state-metrics": "kubernetes/kube-state-metrics",
	"prometheus/node-exporter":              "prometheus/node_exporter",
	"prometheus/alertmanager":               "prometheus/alertmanager",
}

var (
	monitorRegistryHostRe = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9.-]*[a-zA-Z0-9])?(?::[0-9]{1,5})?$`)
	monitorRegistryPathRe = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*$`)
	monitorSemverTagRe    = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
	monitorPythonTagRe    = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)-alpine(\d+)\.(\d+)$`)
)

func normalizePrivateRegistry(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("请填写目标私有仓库地址，例如 registry.example.com/infra-ops")
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "https://") {
		raw = raw[len("https://"):]
	} else if strings.HasPrefix(lower, "http://") {
		raw = raw[len("http://"):]
	}
	raw = strings.TrimRight(raw, "/")
	if raw == "" || len(raw) > 512 || strings.ContainsAny(raw, "?#@ \t\r\n\\") {
		return "", errors.New("私有仓库地址格式无效，仅填写 registry.example.com[:端口][/项目路径]，不要包含账号、密码或查询参数")
	}
	parts := strings.Split(raw, "/")
	host := parts[0]
	if !monitorRegistryHostRe.MatchString(host) {
		return "", errors.New("私有仓库地址无效：主机名仅支持字母、数字、点和短横线，端口为 1-65535")
	}
	if idx := strings.LastIndex(host, ":"); idx >= 0 {
		port, err := strconv.Atoi(host[idx+1:])
		if err != nil || port < 1 || port > 65535 {
			return "", errors.New("私有仓库端口无效：应为 1-65535")
		}
	}
	for _, seg := range parts[1:] {
		if seg == "" || !monitorRegistryPathRe.MatchString(seg) {
			return "", errors.New("私有仓库项目路径无效：仅支持小写字母、数字、点、下划线和短横线，且不能为空段")
		}
	}
	host = strings.ToLower(host)
	if len(parts) == 1 {
		return host, nil
	}
	return host + "/" + strings.Join(parts[1:], "/"), nil
}

// parseMonitorImageReference 解析默认镜像，返回上游仓库主机、仓库路径、tag、去掉 tag 的镜像基址。
func parseMonitorImageReference(image string) (host, repo, tag, base string, err error) {
	if image == "" || len(image) > 1024 || !imageRef.MatchString(image) {
		return "", "", "", "", fmt.Errorf("镜像地址无效：%s", image)
	}
	ref := image
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	slash := strings.LastIndex(ref, "/")
	if colon := strings.LastIndex(ref, ":"); colon > slash {
		tag = ref[colon+1:]
		ref = ref[:colon]
	}
	if tag == "" {
		return "", "", "", "", fmt.Errorf("镜像地址缺少标签：%s", image)
	}
	parts := strings.Split(ref, "/")
	if len(parts) == 1 {
		host, repo = "docker.io", "library/"+parts[0]
	} else if strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost" {
		host = strings.ToLower(parts[0])
		if host == "index.docker.io" || host == "registry-1.docker.io" {
			host = "docker.io"
		}
		repo = strings.Join(parts[1:], "/")
	} else {
		host, repo = "docker.io", ref
	}
	return host, repo, tag, ref, nil
}

func versionGreater(a, b []int) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return len(a) > len(b)
}

// selectSuitableMonitorTag 只挑选稳定版本，并遵守各组件兼容范围，避免 latest / rc / 跨主版本。
func selectSuitableMonitorTag(tags []string, p monitorVersionPolicy) (string, bool) {
	best := ""
	var bestScore []int
	for _, raw := range tags {
		tag := strings.TrimSpace(raw)
		if tag == "" {
			continue
		}
		var score []int
		switch p.Kind {
		case "python-alpine":
			m := monitorPythonTagRe.FindStringSubmatch(tag)
			if m == nil {
				continue
			}
			vals := make([]int, 5)
			for i := 0; i < 5; i++ {
				vals[i], _ = strconv.Atoi(m[i+1])
			}
			if vals[0] != p.Major || vals[1] != p.Minor {
				continue
			}
			score = []int{vals[2], vals[3], vals[4]}
		default:
			m := monitorSemverTagRe.FindStringSubmatch(tag)
			if m == nil {
				continue
			}
			vals := make([]int, 3)
			for i := 0; i < 3; i++ {
				vals[i], _ = strconv.Atoi(m[i+1])
			}
			if vals[0] != p.Major || (p.Minor >= 0 && vals[1] != p.Minor) {
				continue
			}
			score = vals
		}
		if best == "" || versionGreater(score, bestScore) {
			best, bestScore = tag, score
		}
	}
	return best, best != ""
}

func monitorMigrationGet(ctx context.Context, rawURL, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "infra-ops-monitor-migration")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := monitorMigrationClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("上游仓库返回 HTTP %d", resp.StatusCode)
	}
	if readErr != nil {
		return nil, readErr
	}
	return body, nil
}

func fetchDockerHubTags(ctx context.Context, repo string) ([]string, error) {
	rawURL := strings.TrimRight(monitorMigrationEP.DockerHub, "/") + "/v2/repositories/" + repo + "/tags?page_size=100&ordering=last_updated"
	body, err := monitorMigrationGet(ctx, rawURL, "application/json")
	if err != nil {
		return nil, err
	}
	var out struct {
		Results []struct {
			Name string `json:"name"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("解析 Docker Hub 标签列表失败")
	}
	tags := make([]string, 0, len(out.Results))
	for _, r := range out.Results {
		if r.Name != "" {
			tags = append(tags, r.Name)
		}
	}
	return tags, nil
}

func fetchQuayTags(ctx context.Context, repo string) ([]string, error) {
	rawURL := strings.TrimRight(monitorMigrationEP.Quay, "/") + "/api/v1/repository/" + repo + "/tag/?limit=100&onlyActiveTags=true"
	body, err := monitorMigrationGet(ctx, rawURL, "application/json")
	if err != nil {
		return nil, err
	}
	var out struct {
		Tags []struct {
			Name string `json:"name"`
		} `json:"tags"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("解析 Quay 标签列表失败")
	}
	tags := make([]string, 0, len(out.Tags))
	for _, t := range out.Tags {
		if t.Name != "" {
			tags = append(tags, t.Name)
		}
	}
	return tags, nil
}

func fetchRegistryK8sTags(ctx context.Context, repo string) ([]string, error) {
	rawURL := strings.TrimRight(monitorMigrationEP.RegistryK8s, "/") + "/v2/" + repo + "/tags/list?n=1000"
	body, err := monitorMigrationGet(ctx, rawURL, "application/json")
	if err != nil {
		return nil, err
	}
	var out struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("解析 registry.k8s.io 标签列表失败")
	}
	return out.Tags, nil
}

func fetchGitHubLatestTag(ctx context.Context, repository string) (string, error) {
	rawURL := strings.TrimRight(monitorMigrationEP.GitHub, "/") + "/repos/" + repository + "/releases/latest"
	body, err := monitorMigrationGet(ctx, rawURL, "application/vnd.github+json")
	if err != nil {
		return "", err
	}
	var out struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(body, &out); err != nil || strings.TrimSpace(out.TagName) == "" {
		return "", fmt.Errorf("解析 GitHub Release 版本失败")
	}
	return strings.TrimSpace(out.TagName), nil
}

func fetchOfficialImagesTags(ctx context.Context, library string) ([]string, error) {
	rawURL := strings.TrimRight(monitorMigrationEP.GitHub, "/") + "/repos/docker-library/official-images/contents/library/" + library + "?ref=master"
	body, err := monitorMigrationGet(ctx, rawURL, "application/vnd.github.raw")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	tags := []string{}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		var rest string
		switch {
		case strings.HasPrefix(line, "Tags:"):
			rest = strings.TrimSpace(strings.TrimPrefix(line, "Tags:"))
		case strings.HasPrefix(line, "SharedTags:"):
			rest = strings.TrimSpace(strings.TrimPrefix(line, "SharedTags:"))
		default:
			continue
		}
		for _, tag := range strings.Split(rest, ",") {
			tag = strings.TrimSpace(tag)
			if tag != "" && !seen[tag] {
				seen[tag] = true
				tags = append(tags, tag)
			}
		}
	}
	if len(tags) == 0 {
		return nil, errors.New("官方镜像清单未返回标签")
	}
	return tags, nil
}

// fetchMonitorUpstreamTags 先查询镜像上游仓库；镜像仓库不可达时回退官方 GitHub Release / 官方镜像清单。
func fetchMonitorUpstreamTags(ctx context.Context, host, repo string) ([]string, error) {
	var tags []string
	var primaryErr error
	switch host {
	case "docker.io":
		tags, primaryErr = fetchDockerHubTags(ctx, repo)
	case "quay.io":
		tags, primaryErr = fetchQuayTags(ctx, repo)
	case "registry.k8s.io":
		tags, primaryErr = fetchRegistryK8sTags(ctx, repo)
	default:
		primaryErr = fmt.Errorf("不支持检索上游仓库 %s", host)
	}
	if primaryErr == nil && len(tags) > 0 {
		return tags, nil
	}
	if library, ok := monitorOfficialImagesRepos[repo]; ok {
		if tags, err := fetchOfficialImagesTags(ctx, library); err == nil && len(tags) > 0 {
			return tags, nil
		}
	}
	if gh, ok := monitorGitHubRepos[repo]; ok {
		if tag, err := fetchGitHubLatestTag(ctx, gh); err == nil && tag != "" {
			return []string{tag}, nil
		}
	}
	if primaryErr != nil {
		return nil, primaryErr
	}
	return tags, nil
}

type monitorTagFetchResult struct {
	tags []string
	err  error
}

// resolveMonitorMigrationImages 并行解析各组件源镜像版本与目标私仓镜像地址。
func resolveMonitorMigrationImages(ctx context.Context, registry string, fetcher func(context.Context, string, string) ([]string, error)) ([]object, map[string]string, []string, error) {
	specs := monitorImageCatalog()
	type repoKey struct{ host, repo string }
	unique := map[repoKey]bool{}
	parsed := make([]struct {
		host, repo, tag, base string
	}, len(specs))
	for i, spec := range specs {
		host, repo, tag, base, err := parseMonitorImageReference(spec.DefaultImage)
		if err != nil {
			return nil, nil, nil, err
		}
		parsed[i] = struct {
			host, repo, tag, base string
		}{host, repo, tag, base}
		unique[repoKey{host, repo}] = true
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	results := map[repoKey]monitorTagFetchResult{}
	for key := range unique {
		wg.Add(1)
		go func(key repoKey) {
			defer wg.Done()
			tags, err := fetcher(fetchCtx, key.host, key.repo)
			mu.Lock()
			results[key] = monitorTagFetchResult{tags: tags, err: err}
			mu.Unlock()
		}(key)
	}
	wg.Wait()
	items := make([]object, 0, len(specs))
	images := map[string]string{}
	warnings := []string{}
	seenWarn := map[string]bool{}
	for i, spec := range specs {
		p := parsed[i]
		res := results[repoKey{p.host, p.repo}]
		version := ""
		resolved := false
		if res.err == nil && len(res.tags) > 0 {
			version, resolved = selectSuitableMonitorTag(res.tags, spec.Policy)
		}
		if !resolved {
			version = p.tag
			reason := "未找到符合兼容范围的稳定版本"
			if res.err != nil {
				reason = "上游仓库不可达或查询失败"
			}
			w := fmt.Sprintf("%s：未能从上游仓库检索到兼容版本（%s），使用内置兼容版本 %s", spec.Name, reason, spec.DefaultImage)
			if !seenWarn[w] {
				seenWarn[w] = true
				warnings = append(warnings, w)
			}
		}
		source := p.base + ":" + version
		repoParts := strings.Split(p.repo, "/")
		targetName := repoParts[len(repoParts)-1]
		target := source
		if registry != "" {
			target = registry + "/" + targetName + ":" + version
		}
		if len(target) > 1024 || !imageRef.MatchString(target) {
			return nil, nil, nil, fmt.Errorf("生成的镜像地址无效：%s", target)
		}
		if len(source) > 1024 || !imageRef.MatchString(source) {
			return nil, nil, nil, fmt.Errorf("源镜像地址无效：%s", source)
		}
		images[spec.Name] = target
		items = append(items, object{
			"name": spec.Name, "source": source, "target": target, "version": version,
			"resolved": resolved, "repository": p.host + "/" + p.repo,
		})
	}
	return items, images, warnings, nil
}

func buildMigrationPrompt(registry string, items []object, warnings []string, configJSON string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# infra-ops Kubernetes 监控套件 · 私有仓库镜像迁移\n\n目标私有仓库：`%s`\n\n", registry)
	b.WriteString("目标集群命名空间：`infra-ops-addons`\n\n")
	b.WriteString("你的任务：在本机拉取下列源镜像（本地已存在的无需拉取），重新 tag 为目标私仓地址并推送，全部成功后生成一份可直接导入 infra-ops 监控中心「套件管理」的镜像配置 JSON。\n\n")
	b.WriteString("## 安全与执行要求\n\n")
	b.WriteString("- 使用本机可用的容器工具（优先 `docker`；没有时可使用 `podman` 或 `nerdctl` 的等价命令）。\n")
	b.WriteString("- 拉取前先检查本地镜像：`docker image inspect <源镜像>` 或 `docker image inspect <目标镜像>` 成功时说明本地已存在，无需拉取（跳过 pull）；本地不存在时才拉取。\n")
	b.WriteString("- 必须先用本机已有凭据检索私有仓库：本机已配置 `docker login` / Docker 凭据时，直接执行 `docker manifest inspect <目标镜像>`（或使用本机 Docker 凭据访问 Registry v2 API `GET /v2/<仓库>/manifests/<tag>`）确认目标镜像是否已存在；不要重新索取、记录、回显或写入任何用户名、密码、令牌到命令、文件或最终回复，只有返回未认证时才提示用户检查本机 `docker login`。\n")
	b.WriteString("- 目标私有仓库已存在对应镜像时，直接跳过 tag 与 push 并视为已完成；目标私仓不存在时：本地已有源镜像或目标镜像则无需 pull，否则先 pull，再 tag 并 push。\n")
	b.WriteString("- 镜像拉取和推送都必须多线程（并发）处理，禁止逐条串行执行；使用并发任务队列（如 bash `xargs -P \"${JOBS:-4}\"`、后台 jobs + wait，或 PowerShell `ForEach-Object -Parallel`），默认并发 4，可按仓库限流情况调整；每个镜像分别输出结果并汇总失败项。\n")
	b.WriteString("- 只执行 `docker pull` / `docker tag` / `docker push` 和校验，不要修改镜像内容，不要改动源镜像 tag。\n")
	b.WriteString("- 目标镜像地址必须与下表完全一致，不要自行更改组件键名、仓库名或 tag；任一镜像拉取或推送失败时立即停止后续推送并明确报告失败组件、源镜像与错误原因，不要伪造成功。\n")
	b.WriteString("- 所有镜像确认在私有仓库可检索（推送成功或原本已存在）后，输出一份 UTF-8、无注释的 JSON（结构见文末）；安装时仍由用户在界面手动选择 StorageClass，JSON 不包含存储配置。\n\n")
	b.WriteString("## 镜像清单（源镜像 → 目标镜像）\n\n")
	b.WriteString("| 组件键名 | 源镜像（拉取） | 目标镜像（推送 / 安装） | 版本来源 |\n")
	b.WriteString("| --- | --- | --- | --- |\n")
	seenTarget := map[string]bool{}
	for _, item := range items {
		sourceKind := "上游仓库检索"
		if item["name"] == scComponent {
			sourceKind = "官方固定版本"
		} else if item["resolved"] != true {
			sourceKind = "内置兼容版本（上游检索失败）"
		}
		fmt.Fprintf(&b, "| %s | `%s` | `%s` | %s |\n", str(item["name"]), str(item["source"]), str(item["target"]), sourceKind)
	}
	b.WriteString("\n## 本机并发拉取与推送脚本（bash 示例，默认并发 4）\n\n")
	b.WriteString("脚本先并发检索私有仓库、按需拉取并 tag，再并发 push，最后并发校验；可把 `DOCKER` 替换为 `podman` / `nerdctl`，也可改用 PowerShell 并行实现。\n\n```bash\n")
	b.WriteString("set -u\n")
	b.WriteString("JOBS=\"${JOBS:-4}\"\n")
	b.WriteString("DOCKER=\"${DOCKER:-docker}\"\n")
	b.WriteString("PAIRS_FILE=\"$(mktemp)\"\n")
	b.WriteString("cat > \"$PAIRS_FILE\" <<'EOF'\n")
	for _, item := range items {
		target := str(item["target"])
		if seenTarget[target] {
			continue
		}
		seenTarget[target] = true
		fmt.Fprintf(&b, "%s\t%s\n", str(item["source"]), target)
	}
	b.WriteString("EOF\n\n")
	b.WriteString("# 使用本机已有 Docker 凭据检索私有仓库；无需再次登录或输出凭据\n")
	b.WriteString("registry_has() {\n  \"$DOCKER\" manifest inspect \"$1\" >/dev/null 2>&1\n}\n\n")
	b.WriteString("# 阶段 1：并发检索私仓 + 本地已有则跳过 pull + 按需 tag\n")
	b.WriteString("prepare_image() {\n")
	b.WriteString("  local src=\"$1\" dst=\"$2\"\n")
	b.WriteString("  if registry_has \"$dst\"; then\n    echo \"SKIP (私有仓库已存在): $dst\"\n    return 0\n  fi\n")
	b.WriteString("  if ! \"$DOCKER\" image inspect \"$src\" >/dev/null 2>&1 && ! \"$DOCKER\" image inspect \"$dst\" >/dev/null 2>&1; then\n")
	b.WriteString("    echo \"PULL: $src\"\n    \"$DOCKER\" pull \"$src\" || return 1\n  else\n    echo \"SKIP pull (本地已存在): $src\"\n  fi\n")
	b.WriteString("  if [ \"$src\" != \"$dst\" ] && \"$DOCKER\" image inspect \"$src\" >/dev/null 2>&1; then\n    \"$DOCKER\" tag \"$src\" \"$dst\" || return 1\n  fi\n")
	b.WriteString("  \"$DOCKER\" image inspect \"$dst\" >/dev/null 2>&1\n}\n\n")
	b.WriteString("# 阶段 2：并发 push；push 前再次检索私仓，已存在则跳过\n")
	b.WriteString("push_image() {\n  local src=\"$1\" dst=\"$2\"\n")
	b.WriteString("  if registry_has \"$dst\"; then\n    echo \"SKIP push (私有仓库已存在): $dst\"\n    return 0\n  fi\n")
	b.WriteString("  \"$DOCKER\" image inspect \"$dst\" >/dev/null 2>&1 || { echo \"MISSING local image: $dst\"; return 1; }\n")
	b.WriteString("  echo \"PUSH: $dst\"\n  \"$DOCKER\" push \"$dst\"\n}\n\n")
	b.WriteString("# 阶段 3：并发校验目标镜像已在私有仓库可检索\n")
	b.WriteString("verify_image() {\n  local src=\"$1\" dst=\"$2\"\n")
	b.WriteString("  registry_has \"$dst\" || { echo \"VERIFY FAILED: $dst\"; return 1; }\n")
	b.WriteString("  echo \"OK: $dst\"\n}\n\n")
	b.WriteString("export DOCKER\nexport -f registry_has prepare_image push_image verify_image\n\n")
	b.WriteString("if ! xargs -P \"$JOBS\" -n 2 bash -c 'prepare_image \"$1\" \"$2\" || { echo \"PREPARE_FAILED $1 -> $2\"; exit 255; }' _ < \"$PAIRS_FILE\"; then\n")
	b.WriteString("  echo \"阶段 1 存在失败项，已停止后续推送\"; exit 1\nfi\n")
	b.WriteString("if ! xargs -P \"$JOBS\" -n 2 bash -c 'push_image \"$1\" \"$2\" || { echo \"PUSH_FAILED $1 -> $2\"; exit 255; }' _ < \"$PAIRS_FILE\"; then\n")
	b.WriteString("  echo \"阶段 2 推送失败，已停止校验\"; exit 1\nfi\n")
	b.WriteString("if ! xargs -P \"$JOBS\" -n 2 bash -c 'verify_image \"$1\" \"$2\" || exit 255' _ < \"$PAIRS_FILE\"; then\n")
	b.WriteString("  echo \"阶段 3 校验失败\"; exit 1\nfi\n")
	b.WriteString("echo \"全部镜像已完成\"\n")
	b.WriteString("```\n\n")
	b.WriteString("如果本机尚未登录私有仓库，请让用户先执行 `docker login <私有仓库主机>`，不要在任何输出中记录凭据；本机已有凭据时直接使用现有登录状态检索私有仓库。\n\n")
	b.WriteString("## 版本兼容范围\n\n")
	b.WriteString("- VictoriaMetrics（vmsingle / vmagent / vmalert）：仅 `v1.x` 稳定版本。\n")
	b.WriteString("- kube-state-metrics：仅 `v2.x` 稳定版本。\n")
	b.WriteString("- node-exporter：仅 `v1.x` 稳定版本。\n")
	b.WriteString("- Alertmanager：仅 `v0.x` 稳定版本。\n")
	b.WriteString("- notify-adapter / cert-prober：仅 Python `3.15` 稳定镜像（`3.15-alpine` 或 `3.15.x-alpine3.x`），禁止 `3.16+`、预发布版或跨次版本。\n")
	b.WriteString("- 禁止使用 `latest`、`rc`、`beta`、跨主版本或带非稳定后缀的 tag。\n")
	if len(warnings) > 0 {
		b.WriteString("\n## 上游版本检索说明\n\n")
		b.WriteString("以下组件未能从上游仓库确认最新稳定版本，已使用经过验证的内置兼容版本；如果本机可访问上游 Hub，请在同一兼容范围内核对，避免使用不兼容版本：\n\n")
		for _, w := range warnings {
			fmt.Fprintf(&b, "- %s\n", w)
		}
	}
	b.WriteString("\n## 最终输出 JSON\n\n")
	b.WriteString("请只生成与下面结构一致的 JSON（`images` 是组件键名到目标镜像地址的键值对）；确认每个镜像已推送成功后，将相同内容作为最终安装配置返回给用户：\n\n")
	b.WriteString("```json\n")
	b.WriteString(configJSON)
	b.WriteString("\n```\n")
	return b.String()
}

// buildMonitorImageMigration 生成 AI 提示词与可直接导入的镜像配置 JSON。
func buildMonitorImageMigration(ctx context.Context, registryRaw string, fetcher func(context.Context, string, string) ([]string, error), includeStorage ...bool) (object, error) {
	registry, err := normalizePrivateRegistry(registryRaw)
	if err != nil {
		return nil, err
	}
	if fetcher == nil {
		fetcher = fetchMonitorUpstreamTags
	}
	items, images, warnings, err := resolveMonitorMigrationImages(ctx, registry, fetcher)
	if err != nil {
		return nil, err
	}
	if len(includeStorage) > 0 && includeStorage[0] {
		_, repo, tag, _, err := parseMonitorImageReference(scImage)
		if err != nil {
			return nil, err
		}
		target := registry + "/" + scComponent + ":" + tag
		if !imageRef.MatchString(target) || len(target) > 1024 {
			return nil, errors.New("供给器目标地址无效")
		}
		images[scComponent] = target
		items = append(items, object{"name": scComponent, "source": scImage, "target": target, "version": tag, "resolved": true, "repository": "registry.k8s.io/" + repo})
	}
	config := object{"version": 1, "registry": registry, "images": images}
	configJSON, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, errors.New("生成镜像配置失败")
	}
	prompt := buildMigrationPrompt(registry, items, warnings, string(configJSON))
	return object{
		"registry": registry, "items": items, "config": config,
		"configJSON": string(configJSON), "prompt": prompt, "warnings": warnings,
	}, nil
}
