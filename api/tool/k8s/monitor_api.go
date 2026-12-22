package k8s

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type monitorCacheItem struct {
	data any
	at   time.Time
}

var monitorViewCache = struct {
	sync.Mutex
	items map[string]monitorCacheItem
}{items: map[string]monitorCacheItem{}}

const monitorCacheTTL = 8 * time.Second

func monitorCacheKey(c *gin.Context, prefix string) string {
	return c.Param("id") + "|" + c.Query("rev") + "|" + prefix + "|" + c.Request.URL.RawQuery
}

func cacheGet(key string) (any, bool) {
	monitorViewCache.Lock()
	defer monitorViewCache.Unlock()
	item, ok := monitorViewCache.items[key]
	if !ok || time.Since(item.at) > monitorCacheTTL {
		if ok {
			delete(monitorViewCache.items, key)
		}
		return nil, false
	}
	return item.data, true
}

func cacheSet(key string, data any) {
	monitorViewCache.Lock()
	defer monitorViewCache.Unlock()
	if len(monitorViewCache.items) > 400 {
		for k, item := range monitorViewCache.items {
			if time.Since(item.at) > monitorCacheTTL {
				delete(monitorViewCache.items, k)
			}
		}
		if len(monitorViewCache.items) > 400 {
			monitorViewCache.items = map[string]monitorCacheItem{}
		}
	}
	monitorViewCache.items[key] = monitorCacheItem{data: data, at: time.Now()}
}

func (h handler) monitorMetrics(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	view := c.Query("view")
	if view == "" {
		view = "overview"
	}
	proxy, source, err := v.vmSource(c.Request.Context())
	if err != nil {
		return nil, err
	}
	if proxy == "" {
		return object{"installed": false, "view": view, "source": ""}, nil
	}
	key := monitorCacheKey(c, "metrics")
	if cached, ok := cacheGet(key); ok {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 18*time.Second)
	defer cancel()
	data, err := v.monitorMetrics(ctx, proxy, view, map[string]string{
		"node": c.Query("node"), "namespace": c.Query("namespace"), "pod": c.Query("pod"),
		"persistentvolumeclaim": c.Query("persistentvolumeclaim"),
	})
	if err != nil {
		return nil, err
	}
	if objData, ok := data.(object); ok {
		objData["installed"] = true
		objData["source"] = source
		objData["view"] = view
	}
	cacheSet(key, data)
	return data, nil
}

func (h handler) monitorTrends(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	proxy, source, err := v.vmSource(c.Request.Context())
	if err != nil {
		return nil, err
	}
	if proxy == "" {
		return object{"installed": false, "source": ""}, nil
	}
	start, end, step, minutes, err := rangeWindow(c.Query("minutes"), c.Query("start"), c.Query("end"), time.Now())
	if err != nil {
		return nil, err
	}
	if c.Query("start") == "" && c.Query("end") == "" {
		start -= end % step
		end -= end % step
	}
	key := monitorCacheKey(c, "trends")
	if cached, ok := cacheGet(key); ok {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 22*time.Second)
	defer cancel()
	data, err := v.trends(ctx, proxy, start, end, step, minutes)
	if err != nil {
		return nil, err
	}
	if objData, ok := data.(object); ok {
		objData["installed"] = true
		objData["source"] = source
	}
	cacheSet(key, data)
	return data, nil
}

func (h handler) monitorSeries(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	proxy, source, err := v.vmSource(c.Request.Context())
	if err != nil {
		return nil, err
	}
	if proxy == "" {
		return object{"installed": false, "source": ""}, nil
	}
	start, end, step, _, err := rangeWindow(c.Query("minutes"), c.Query("start"), c.Query("end"), time.Now())
	if err != nil {
		return nil, err
	}
	view := c.Query("view")
	if view == "" {
		view = "node"
	}
	key := monitorCacheKey(c, "series")
	if cached, ok := cacheGet(key); ok {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 22*time.Second)
	defer cancel()
	data, err := v.seriesView(ctx, proxy, view, map[string]string{
		"node": c.Query("node"), "namespace": c.Query("namespace"), "pod": c.Query("pod"),
		"persistentvolumeclaim": c.Query("persistentvolumeclaim"),
	}, start, end, step)
	if err != nil {
		return nil, err
	}
	if objData, ok := data.(object); ok {
		objData["installed"] = true
		objData["source"] = source
		objData["view"] = view
	}
	cacheSet(key, data)
	return data, nil
}

func (h handler) monitorImagePrompt(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	var in monitorMigrationAIRequest
	if c.ShouldBindJSON(&in) != nil {
		return nil, errors.New("请求参数格式无效")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 18*time.Second)
	defer cancel()
	if in.UpgradeTargets != nil {
		res, err := v.upgradeMigration(ctx, in.UpgradeTargets)
		if err != nil {
			return nil, err
		}
		res["prompt"] = upgradePrompt(res["items"].([]object), str(res["configJSON"]))
		return res, nil
	}
	return buildMonitorImageMigration(ctx, in.Registry, fetchMonitorUpstreamTags, in.IncludeStorage)
}

func (h handler) monitorSuite(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	info, err := v.suiteInfo(ctx)
	if err != nil {
		return nil, err
	}
	if id, parseErr := strconv.ParseInt(c.Param("id"), 10, 64); parseErr == nil {
		info["installTask"] = monitorInstallTasks.view(id)
	}
	return info, nil
}

func (h handler) monitorAlerts(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	return v.alertsOverview(ctx, c.Query("view"), limit)
}

func (h handler) monitorSilenceCreate(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	var in silenceRequest
	if c.ShouldBindJSON(&in) != nil {
		return nil, errors.New("静默参数格式无效")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 12*time.Second)
	defer cancel()
	return v.createSilence(ctx, in)
}

func (h handler) monitorSilenceDelete(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 12*time.Second)
	defer cancel()
	if err := v.deleteSilence(ctx, c.Param("sid")); err != nil {
		return nil, err
	}
	return true, nil
}

func (h handler) monitorRules(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	rules, configured, err := v.loadRules(ctx)
	if err != nil {
		return nil, err
	}
	channels, _, chErr := v.listChannels(ctx)
	channelViewsOut := []channelView{}
	if chErr == nil {
		channelViewsOut = channelViews(channels)
	}
	return object{
		"rules": rules, "configured": configured, "catalog": ruleMetricCatalog(),
		"channels": channelViewsOut, "targets": []object{
			object{"key": "cluster", "name": "集群"}, object{"key": "node", "name": "节点"},
			object{"key": "pod", "name": "Pod"}, object{"key": "pvc", "name": "PVC"},
			object{"key": "workload", "name": "工作负载"}, object{"key": "component", "name": "套件组件"},
		},
	}, nil
}

func (h handler) monitorRuleSave(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	var in alertRule
	if c.ShouldBindJSON(&in) != nil {
		return nil, errors.New("规则参数格式无效")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	rules, _, err := v.loadRules(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.ID) == "" {
		in.ID = newRuleID()
	}
	if err := normalizeRule(&in, false); err != nil {
		return nil, fmt.Errorf("规则校验失败：%w", err)
	}
	proxy, _, err := v.vmSource(ctx)
	if err != nil {
		return nil, err
	}
	if proxy == "" {
		return nil, errors.New("请先安装监控套件并等待 VictoriaMetrics 就绪后再保存告警规则")
	}
	if _, err := v.previewRule(ctx, proxy, in); err != nil {
		return nil, err
	}
	replaced := false
	for i := range rules {
		if rules[i].ID == in.ID {
			rules[i] = in
			replaced = true
			break
		}
	}
	if !replaced {
		rules = append(rules, in)
	}
	saved, warning, err := v.saveRules(ctx, rules)
	if err != nil {
		return nil, err
	}
	return object{"rules": saved, "reloadWarning": warning, "rule": in}, nil
}

func (h handler) monitorRuleDelete(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	id := c.Param("rid")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	rules, _, err := v.loadRules(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]alertRule, 0, len(rules))
	found := false
	for _, rule := range rules {
		if rule.ID == id {
			found = true
			continue
		}
		out = append(out, rule)
	}
	if !found {
		return nil, errors.New("未找到要删除的告警规则")
	}
	saved, warning, err := v.saveRules(ctx, out)
	if err != nil {
		return nil, err
	}
	return object{"rules": saved, "reloadWarning": warning}, nil
}

func (h handler) monitorRuleBatch(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	var in struct {
		Action string   `json:"action"`
		IDs    []string `json:"ids"`
	}
	if c.ShouldBindJSON(&in) != nil || len(in.IDs) == 0 {
		return nil, errors.New("请选择要批量操作的规则")
	}
	if len(in.IDs) > 200 {
		return nil, errors.New("单次批量操作规则过多")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	rules, _, err := v.loadRules(ctx)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, id := range in.IDs {
		ids[id] = true
	}
	out := make([]alertRule, 0, len(rules))
	changed := 0
	for _, rule := range rules {
		if !ids[rule.ID] {
			out = append(out, rule)
			continue
		}
		changed++
		switch in.Action {
		case "enable":
			rule.Enabled = true
			out = append(out, rule)
		case "disable":
			rule.Enabled = false
			out = append(out, rule)
		case "delete":
		default:
			return nil, errors.New("不支持的批量操作")
		}
	}
	if changed == 0 {
		return nil, errors.New("未找到匹配的告警规则")
	}
	saved, warning, err := v.saveRules(ctx, out)
	if err != nil {
		return nil, err
	}
	return object{"rules": saved, "changed": changed, "reloadWarning": warning}, nil
}

func (h handler) monitorRulePreview(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	var in alertRule
	if c.ShouldBindJSON(&in) != nil {
		return nil, errors.New("规则参数格式无效")
	}
	proxy, _, err := v.vmSource(c.Request.Context())
	if err != nil {
		return nil, err
	}
	if proxy == "" {
		return nil, errors.New("监控套件尚未安装或未就绪，无法校验表达式")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	return v.previewRule(ctx, proxy, in)
}

func (h handler) monitorChannels(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	channels, configured, err := v.listChannels(ctx)
	if err != nil {
		return nil, err
	}
	return object{"channels": channelViews(channels), "configured": configured, "feishuPreview": robotMessage(notifyChannel{Type: "feishu"}, feishuSample(clusterNameFor(c.Param("id"))))["card"]}, nil
}

func (h handler) monitorChannelSave(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	var in notifyChannel
	if c.ShouldBindJSON(&in) != nil {
		return nil, errors.New("通知渠道参数格式无效")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	channels, _, err := v.listChannels(ctx)
	if err != nil {
		return nil, err
	}
	isNew := strings.TrimSpace(in.ID) == ""
	if isNew {
		in.ID = newChannelID()
	}
	var existing *notifyChannel
	for i := range channels {
		if channels[i].ID == in.ID {
			existing = &channels[i]
			break
		}
	}
	if existing == nil && !isNew {
		return nil, errors.New("未找到要编辑的通知渠道")
	}
	in = mergeChannelSecrets(in, existing)
	if err := validateChannel(&in); err != nil {
		return nil, err
	}
	if existing != nil {
		for i := range channels {
			if channels[i].ID == in.ID {
				channels[i] = in
				break
			}
		}
	} else {
		channels = append(channels, in)
	}
	if err := v.saveChannels(ctx, channels); err != nil {
		return nil, err
	}
	return object{"channel": in.view(), "channels": channelViews(channels)}, nil
}

func (h handler) monitorChannelDelete(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	id := c.Param("cid")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	channels, _, err := v.listChannels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]notifyChannel, 0, len(channels))
	found := false
	for _, ch := range channels {
		if ch.ID == id {
			found = true
			continue
		}
		out = append(out, ch)
	}
	if !found {
		return nil, errors.New("未找到要删除的通知渠道")
	}
	if err := v.saveChannels(ctx, out); err != nil {
		return nil, err
	}
	return object{"channels": channelViews(out)}, nil
}

func (h handler) monitorChannelTest(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	var in notifyChannel
	if c.ShouldBindJSON(&in) != nil {
		return nil, errors.New("通知渠道参数格式无效")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	channels, _, loadErr := v.listChannels(ctx)
	var existing *notifyChannel
	if loadErr == nil {
		for i := range channels {
			if channels[i].ID == in.ID && in.ID != "" {
				existing = &channels[i]
				break
			}
		}
	}
	in = mergeChannelSecrets(in, existing)
	if err := validateChannel(&in); err != nil {
		return nil, err
	}
	clusterName := clusterNameFor(c.Param("id"))
	if err := testNotifyChannel(ctx, in, clusterName); err != nil {
		return nil, errors.New("测试发送失败：" + sanitizeNotifyError(err))
	}
	if in.Type == "feishu" {
		return object{"ok": true, "message": "桌面端已发送测试卡片。实际告警由集群中的 notify-adapter 发送。"}, nil
	}
	return object{"ok": true, "message": "测试通知已发送，请检查接收端"}, nil
}

func (h handler) monitorNotifications(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 || limit > 2000 {
		limit = 300
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 12*time.Second)
	defer cancel()
	records, cardVersion, err := v.adapterNotifications(ctx, limit)
	if err != nil {
		return object{"available": false, "items": []object{}, "note": "未检测到通知适配器或发送记录不可读（请升级监控套件）。"}, nil
	}
	return object{"available": true, "items": records, "feishuCardVersion": cardVersion, "feishuCardsReady": cardVersion >= feishuCardVersion}, nil
}
