package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// Only these mounted files belong to the suite. Never reconcile user rules,
// channels, storage, pull credentials or entire Pod templates during an upgrade.
type upgradeFile struct{ component, config, key, annotation string }

var upgradeFiles = []upgradeFile{
	{"notify-adapter", "notify-adapter-script", "adapter.py", "infra-ops.io/notify-script"},
	{"alertmanager", "alertmanager-config", "alertmanager.yml", "infra-ops.io/alertmanager-config"},
	{"vmagent", "scrape", "scrape.yml", "infra-ops.io/scrape-config"},
	{"cert-prober", "cert-prober-script", "prober.py", "infra-ops.io/prober-script"},
}

type upgradePatch struct {
	Path string
	Body object
}

// During a rollout the Service can still send the version probe to an old Pod.
func adapterRolloutReady(deploy object) bool {
	spec, status := obj(deploy["spec"]), obj(deploy["status"])
	generation, _ := obj(deploy["metadata"])["generation"].(float64)
	if spec["paused"] == true || generation <= 0 || status["observedGeneration"] != generation {
		return false
	}
	replicas := float64(1)
	if spec["replicas"] != nil {
		replicas, _ = spec["replicas"].(float64)
	}
	return replicas > 0 && status["replicas"] == replicas && status["updatedReplicas"] == replicas &&
		status["readyReplicas"] == replicas && status["availableReplicas"] == replicas
}

func (v connection) configChanges(ctx context.Context, selected []string) ([]object, []upgradePatch, error) {
	resources := map[string]monitorResource{}
	for _, r := range monitorPlan("") {
		resources[str(r.body["kind"])+"/"+str(obj(r.body["metadata"])["name"])] = r
	}
	changes := []object{}
	var patches []upgradePatch
	for _, file := range upgradeFiles {
		if len(selected) > 0 && !containsString(selected, file.component) {
			continue
		}
		cm := resources["ConfigMap/"+file.config]
		deploy := resources["Deployment/"+file.component]
		desired := str(obj(cm.body["data"])[file.key])
		if desired == "" || deploy.path == "" {
			return nil, nil, fmt.Errorf("%s 缺少内置配置", file.component)
		}
		row := object{"name": file.component, "file": file.key}
		changes = append(changes, row)
		var live [2]object
		for i, r := range []monitorResource{cm, deploy} {
			path := r.path + "/" + str(obj(r.body["metadata"])["name"])
			raw, err := v.request(ctx, path, "")
			if errors.Is(err, apiStatus(404)) {
				row["note"] = "组件或配置缺失，请使用完整修复"
				break
			}
			if err != nil {
				return nil, nil, fmt.Errorf("读取 %s 失败：%w", file.component, err)
			}
			if json.Unmarshal(raw, &live[i]) != nil || validateMonitorOwnership(live[i], r, monitorApplyOptions{}) != nil {
				row["note"] = "资源归属异常或正在删除，已跳过"
				break
			}
			meta := obj(live[i]["metadata"])
			if str(meta["uid"]) == "" || str(meta["resourceVersion"]) == "" {
				return nil, nil, fmt.Errorf("%s 缺少资源版本", file.component)
			}
		}
		if row["note"] != nil {
			continue
		}
		tmpl := obj(obj(live[1]["spec"])["template"])
		tm := obj(tmpl["metadata"])
		mounted := false
		for _, vol := range arr(obj(tmpl["spec"])["volumes"]) {
			if obj(obj(vol)["configMap"])["name"] == file.config {
				mounted = true
			}
		}
		if !mounted || obj(tm["labels"])["app.kubernetes.io/part-of"] != "infra-ops-monitor" {
			row["note"] = "组件挂载与套件不符，请使用完整修复"
			continue
		}
		hash := revision([]byte(desired))
		old := str(obj(tm["annotations"])[file.annotation])
		changed := str(obj(live[0]["data"])[file.key]) != desired
		// Persist the same marker on both resources so a failed rollout patch
		// is retried even when the mounted file was already updated.
		const marker = "infra-ops.io/config-update"
		cmMeta := obj(live[0]["metadata"])
		generation := str(obj(cmMeta["annotations"])[marker])
		pending := generation != "" && generation != str(obj(tm["annotations"])[marker])
		// Legacy notification Pods may predate the fingerprint and still be
		// running code loaded before the mounted ConfigMap was updated.
		stale := old != hash && (old != "" || file.component == "notify-adapter" || file.component == "alertmanager")
		annotations := object{file.annotation: hash}
		if !changed && !pending && !stale {
			if file.component != "notify-adapter" {
				continue
			}
			if !adapterRolloutReady(live[1]) {
				row["note"] = "通知适配器尚未全部就绪，请待部署完成后重新检测"
				continue
			}
			probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, version, err := v.adapterNotifications(probeCtx, 1)
			cancel()
			if err != nil {
				row["note"] = "无法确认通知适配器运行版本，请检查服务后重新检测"
				continue
			}
			if version >= feishuCardVersion {
				row["feishuCardsReady"] = true
				continue
			}
			// Keep preview and confirmation identical for the same Deployment.
			meta := obj(live[1]["metadata"])
			annotations["infra-ops.io/notify-reload"] = revision([]byte(str(meta["uid"]) + ":" + str(meta["resourceVersion"])))
			row["note"] = "运行中的通知适配器仍为旧版，重新加载以启用飞书卡片"
		}
		row["changed"] = true
		row["configChanged"] = changed
		metadata := func(i int) object {
			m := obj(live[i]["metadata"])
			return object{"uid": m["uid"], "resourceVersion": m["resourceVersion"]}
		}
		if changed {
			m := metadata(0)
			generation = revision([]byte(hash + ":" + str(cmMeta["uid"]) + ":" + str(cmMeta["resourceVersion"])))
			m["annotations"] = object{"infra-ops.io/manifest": revision(mustJSONBytes(cm.body)), marker: generation}
			patches = append(patches, upgradePatch{cm.path + "/" + file.config, object{"metadata": m, "data": object{file.key: desired}}})
		}
		if generation != "" {
			annotations[marker] = generation
		}
		patches = append(patches, upgradePatch{deploy.path + "/" + file.component, object{"metadata": metadata(1), "spec": object{"template": object{"metadata": object{"annotations": annotations}}}}})
	}
	return changes, patches, nil
}

func (h handler) monitorUpgrade(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 75*time.Second)
	defer cancel()
	if c.Request.Method == "GET" {
		if c.Query("images") == "1" {
			current, err := v.monitorImages(ctx)
			if err != nil {
				return nil, err
			}
			items, _, _, err := resolveMonitorMigrationImages(ctx, "", fetchMonitorUpstreamTags)
			if err != nil {
				return nil, err
			}
			return imageUpgrades(current.([]object), items), nil
		}
		var selected []string
		if c.Query("component") == "notify-adapter" {
			selected = []string{"notify-adapter"}
		}
		rows, _, err := v.configChanges(ctx, selected)
		return rows, err
	}
	var in struct {
		Components    []string
		Plan, Confirm string
		Preview       bool
	}
	if c.ShouldBindJSON(&in) != nil || len(in.Components) == 0 || (!in.Preview && (in.Plan == "" || in.Confirm != monitorNS)) {
		return nil, errors.New("请先选择并预检要升级的配置")
	}
	rows, patches, err := v.configChanges(ctx, in.Components)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(in.Components) {
		return nil, errors.New("无效或重复的组件")
	}
	for _, row := range rows {
		if row["changed"] != true {
			return nil, fmt.Errorf("%s 状态已变化，请重新检测", row["name"])
		}
	}
	plan := revision(mustJSONBytes(patches))
	if !in.Preview && plan != in.Plan {
		return nil, errors.New("资源版本已变化，请重新检测并确认")
	}
	if err := v.patchUpgrade(ctx, patches, in.Preview); err != nil {
		return nil, err
	}
	return object{"plan": plan, "items": rows}, nil
}

func (v connection) patchUpgrade(ctx context.Context, patches []upgradePatch, preview bool) error {
	for i, p := range patches {
		path := p.Path
		if preview {
			path += "?dryRun=All"
		}
		stream, err := v.openMethod(ctx, "PATCH", path, mustJSON(p.Body))
		if err != nil {
			return fmt.Errorf("%s 更新失败（已处理 %d / %d 项），请重新检测：%w", p.Path, i, len(patches), err)
		}
		stream.Close()
	}
	return nil
}

// Compare tags in the upstream compatibility range, preserving the exact repository
// path (including custom names and ports) from each installed workload.
func imageUpgrades(rows, items []object) []object {
	byName := map[string]object{}
	for _, item := range items {
		byName[str(item["name"])] = item
	}
	for _, row := range rows {
		name := str(row["name"])
		item := byName[name]
		switch {
		case row["installed"] != true:
			row["note"] = "未安装"
		case item["resolved"] != true:
			row["note"] = "上游版本未确认，保留当前镜像"
		default:
			delta, err := upgradeImage(name, str(row["previous"]), str(item["version"]))
			if err != nil {
				row["note"] = err.Error()
				continue
			}
			if delta != nil {
				for k, v := range delta {
					row[k] = v
				}
			}
		}
	}
	return rows
}

func upgradeImage(name, current, tag string) (object, error) {
	for _, spec := range monitorImageCatalog() {
		if spec.Name != name {
			continue
		}
		host, repo, old, base, err := parseMonitorImageReference(current)
		if err != nil || strings.Contains(current, "@") {
			return nil, errors.New("固定摘要或自定义镜像，请手动核对")
		}
		sourceHost, sourceRepo, defaultTag, sourceBase, _ := parseMonitorImageReference(spec.DefaultImage)
		if _, ok := selectSuitableMonitorTag([]string{tag}, spec.Policy); !ok {
			return nil, errors.New("上游版本不兼容")
		}
		if _, ok := selectSuitableMonitorTag([]string{old}, spec.Policy); !ok {
			if old == defaultTag && spec.Policy.Kind == "python-alpine" {
				return nil, errors.New("浮动标签，保留当前镜像")
			}
			return nil, errors.New("自定义版本，保留当前镜像")
		}
		best, _ := selectSuitableMonitorTag([]string{old, tag}, spec.Policy)
		if best == old {
			return nil, nil
		}
		target := base + ":" + tag
		if len(target) > 1024 || !imageRef.MatchString(target) {
			return nil, errors.New("目标镜像地址无效")
		}
		return object{"source": sourceBase + ":" + tag, "target": target, "tag": tag, "private": host != sourceHost || repo != sourceRepo}, nil
	}
	return nil, errors.New("未知组件")
}

func upgradePrompt(items []object, config string) string {
	var b strings.Builder
	b.WriteString("# infra-ops 监控套件 · 增量镜像迁移\n\n仅处理以下源镜像 → 目标镜像，保持仓库、路径和标签不变。不要修改集群、存储或其他镜像。\n\n")
	seen := map[string]bool{}
	for _, item := range items {
		target := str(item["target"])
		if !seen[target] {
			fmt.Fprintf(&b, "- %s → %s\n", item["source"], target)
			seen[target] = true
		}
	}
	b.WriteString("\n使用本机 Docker 登录状态，不读取或输出凭据。按目标去重，最多 4 路并发。先用 docker manifest inspect 检查目标，已存在则跳过。仅确认不存在时才迁移，遇到权限或网络错误请停止并报告。\n")
	b.WriteString("本地缺少源镜像才执行 docker pull，然后 docker tag、docker push，逐一复查目标。失败时报告具体镜像和原因，全部成功后只返回以下 JSON。\n\n```json\n")
	b.WriteString(config)
	b.WriteString("\n```\n")
	return b.String()
}

// Pin the versions chosen in the comparison. Never fetch another tag during migration.
func (v connection) upgradeMigration(ctx context.Context, targets map[string]string) (object, error) {
	if len(targets) == 0 {
		return nil, errors.New("没有选择待迁移镜像")
	}
	current, err := v.monitorImages(ctx)
	if err != nil {
		return nil, err
	}
	items := []object{}
	registry := ""
	seen := map[string]string{}
	for _, row := range current.([]object) {
		name := str(row["name"])
		target, ok := targets[name]
		if !ok {
			continue
		}
		_, _, tag, base, err := parseMonitorImageReference(target)
		if err != nil {
			return nil, err
		}
		delta, err := upgradeImage(name, str(row["previous"]), tag)
		if err != nil || delta == nil || delta["target"] != target || delta["private"] != true {
			return nil, fmt.Errorf("%s 镜像已变化或目标无效，请重新检测", name)
		}
		idx := strings.LastIndex(base, "/")
		if idx <= 0 {
			return nil, errors.New("无法识别私仓地址")
		}
		prefix, err := normalizePrivateRegistry(base[:idx])
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			registry = prefix
		} else if registry != prefix {
			registry = ""
		}
		if src := seen[target]; src != "" && src != delta["source"] {
			return nil, errors.New("目标镜像冲突，请分别核对")
		}
		seen[target] = str(delta["source"])
		items = append(items, object{"name": name, "source": delta["source"], "target": target, "version": tag, "resolved": true})
	}
	if len(items) != len(targets) {
		return nil, errors.New("存在不支持的组件")
	}
	config := object{"version": 1, "images": targets, "registry": registry}
	raw, _ := json.MarshalIndent(config, "", "  ")
	return object{"registry": registry, "items": items, "config": config, "configJSON": string(raw)}, nil
}
