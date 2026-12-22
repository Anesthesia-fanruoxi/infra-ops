package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gin-gonic/gin"
	"infra-ops/common/crypto"
	"infra-ops/common/resp"
	"infra-ops/store"
	"infra-ops/store/setting"
	"regexp"
	"strings"
	"time"
)

type handler struct {
	key      *crypto.Service
	settings *setting.SettingsRepo
}
type cluster struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Revision string `json:"revision"`
}

func revision(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func Register(g *gin.RouterGroup, key *crypto.Service, settingsRepo ...*setting.SettingsRepo) {
	var settings *setting.SettingsRepo
	if len(settingsRepo) > 0 {
		settings = settingsRepo[0]
	}
	h := handler{key: key, settings: settings}
	g.GET("", wrap(h.list))
	g.POST("", wrap(h.save))
	g.DELETE("/:id", wrap(h.remove))
	g.DELETE("/:id/pods/:ns/:name", wrap(h.deletePod))
	g.GET("/:id/:kind", wrap(h.resource))
	g.GET("/:id/:kind/stream", h.stream)
	g.GET("/:id/monitor/metrics", wrap(h.monitorMetrics))
	g.GET("/:id/monitor/trends", wrap(h.monitorTrends))
	g.GET("/:id/monitor/series", wrap(h.monitorSeries))
	g.POST("/:id/monitor/storageclass", wrap(h.createMonitorSC))
	g.GET("/:id/monitor/preflight", wrap(h.monitorEnvironment))
	g.GET("/:id/monitor/suite", wrap(h.monitorSuite))
	g.POST("/:id/monitor/images/project", wrap(h.monitorImageProject))
	g.POST("/:id/monitor/images/prompt", wrap(h.monitorImagePrompt))
	g.GET("/:id/monitor/images/ai/status", wrap(h.monitorImageAIStatus))
	g.POST("/:id/monitor/images/ai", h.monitorImageAIMigrate)
	g.GET("/:id/monitor/alerts", wrap(h.monitorAlerts))
	g.POST("/:id/monitor/alerts/silence", wrap(h.monitorSilenceCreate))
	g.DELETE("/:id/monitor/silences/:sid", wrap(h.monitorSilenceDelete))
	g.GET("/:id/monitor/rules", wrap(h.monitorRules))
	g.POST("/:id/monitor/rules", wrap(h.monitorRuleSave))
	g.POST("/:id/monitor/rules/preview", wrap(h.monitorRulePreview))
	g.POST("/:id/monitor/rules/validate", wrap(h.monitorRulePreview))
	g.POST("/:id/monitor/rules/batch", wrap(h.monitorRuleBatch))
	g.GET("/:id/monitor/rules/ai", wrap(h.monitorRuleAI))
	g.POST("/:id/monitor/rules/ai/config", wrap(h.monitorRuleAIConfig))
	g.POST("/:id/monitor/rules/ai/run", wrap(h.monitorRuleAIRun))
	g.DELETE("/:id/monitor/rules/:rid", wrap(h.monitorRuleDelete))
	g.GET("/:id/monitor/channels", wrap(h.monitorChannels))
	g.POST("/:id/monitor/channels", wrap(h.monitorChannelSave))
	g.POST("/:id/monitor/channels/test", wrap(h.monitorChannelTest))
	g.DELETE("/:id/monitor/channels/:cid", wrap(h.monitorChannelDelete))
	g.GET("/:id/monitor/notifications", wrap(h.monitorNotifications))
	g.GET("/:id/monitor/upgrade", wrap(h.monitorUpgrade))
	g.POST("/:id/monitor/upgrade", wrap(h.monitorUpgrade))
	g.POST("/:id/monitor/install", wrap(h.installMonitoring))
	g.GET("/:id/monitor/install/status", wrap(h.monitorInstallStatus))
	g.POST("/:id/monitor/uninstall", wrap(h.uninstallMonitoring))
	g.POST("/:id/operations/:action", wrap(h.operation))
	g.POST("/:id/exec/input", wrap(h.execInput))
	g.POST("/:id/exec/resize", wrap(h.execResize))
	g.POST("/:id/files/write", wrap(h.fileWrite))
	g.POST("/:id/files/mkdir", wrap(h.fileMkdir))
	g.POST("/:id/files/rename", wrap(h.fileRename))
	g.POST("/:id/files/delete", wrap(h.fileDelete))
	g.PATCH("/:id/:kind/:ns/:name/:action", wrap(h.resource))
}
func (h handler) deletePod(c *gin.Context) (any, error) {
	ns, name, uid := c.Param("ns"), c.Param("name"), c.Query("uid")
	if !valid.MatchString(ns) || !valid.MatchString(name) || strings.TrimSpace(uid) == "" {
		return nil, errors.New("缺少有效的命名空间、Pod 名称或 UID")
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	// 同名 Pod 重建后 UID 已变，禁止删除替代实例。保留集群默认优雅终止时间。
	body, _ := json.Marshal(gin.H{"kind": "DeleteOptions", "apiVersion": "v1", "preconditions": gin.H{"uid": uid}})
	ctx, cancel := context.WithTimeout(c.Request.Context(), 12*time.Second)
	defer cancel()
	path := "/api/v1/namespaces/" + ns + "/pods/" + name
	if c.Query("preview") == "true" {
		path += "?dryRun=All"
	}
	stream, err := v.openMethod(ctx, "DELETE", path, string(body))
	if err != nil {
		return nil, err
	}
	stream.Close()
	return true, nil
}
func wrap(f func(*gin.Context) (any, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		data, e := f(c)
		if e != nil {
			resp.Fail(c, 400, e.Error())
			return
		}
		resp.OK(c, data)
	}
}
func (h handler) list(c *gin.Context) (any, error) {
	rows, e := store.DB.Query("SELECT id,name,config FROM k8s_clusters ORDER BY id DESC")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []cluster{}
	for rows.Next() {
		var x cluster
		var b []byte
		if e = rows.Scan(&x.ID, &x.Name, &b); e != nil {
			return nil, e
		}
		x.Revision = revision(b)
		out = append(out, x)
	}
	return out, rows.Err()
}
func (h handler) load(c *gin.Context, id any) (connection, error) {
	var v connection
	var b []byte
	if e := store.DB.QueryRow("SELECT config FROM k8s_clusters WHERE id=?", id).Scan(&b); e != nil || revision(b) != c.Query("rev") {
		return v, errors.New("连接已变更，请重新进入集群")
	}
	raw, e := h.key.Decrypt(b)
	if e != nil {
		return v, e
	}
	return v, json.Unmarshal(raw, &v)
}
func (h handler) save(c *gin.Context) (any, error) {
	var in struct {
		ID           int64
		Name, Config string
	}
	if c.ShouldBindJSON(&in) != nil || strings.TrimSpace(in.Name) == "" {
		return nil, errors.New("请填写集群名称")
	}
	var v connection
	var e error
	if in.ID > 0 {
		v, e = h.load(c, in.ID)
		if e != nil {
			return nil, e
		}
	}
	if in.Config != "" || in.ID == 0 {
		v, e = parse(in.Config)
		if e != nil {
			return nil, e
		}
	}
	if _, e = version(c, v); e != nil {
		return nil, e
	}
	raw, _ := json.Marshal(v)
	b, e := h.key.Encrypt(raw)
	if e != nil {
		return nil, e
	}
	if in.ID > 0 {
		_, e = store.DB.Exec("UPDATE k8s_clusters SET name=?,config=? WHERE id=?", in.Name, b, in.ID)
	} else {
		_, e = store.DB.Exec("INSERT INTO k8s_clusters(name,config) VALUES(?,?)", in.Name, b)
	}
	if e != nil {
		return nil, errors.New("保存失败，请检查名称是否重复")
	}
	return true, nil
}
func (h handler) remove(c *gin.Context) (any, error) {
	if _, e := h.load(c, c.Param("id")); e != nil {
		return nil, e
	}
	_, e := store.DB.Exec("DELETE FROM k8s_clusters WHERE id=?", c.Param("id"))
	return true, e
}
func version(c *gin.Context, v connection) (any, error) {
	b, e := v.request(c.Request.Context(), "/version", "")
	if e != nil {
		return nil, e
	}
	var info struct{ GitVersion string }
	if json.Unmarshal(b, &info) != nil || info.GitVersion == "" {
		return nil, errors.New("未返回 Kubernetes 版本")
	}
	return gin.H{"version": info.GitVersion, "server": v.Server}, nil
}

var valid = regexp.MustCompile("^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$")
var paths = map[string]string{"endpointslices": "/apis/discovery.k8s.io/v1", "horizontalpodautoscalers": "/apis/autoscaling/v2", "poddisruptionbudgets": "/apis/policy/v1", "replicasets": "/apis/apps/v1", "controllerrevisions": "/apis/apps/v1", "persistentvolumeclaims": "/api/v1", "podmetrics": "/apis/metrics.k8s.io/v1beta1", "configmaps": "/api/v1", "secrets": "/api/v1", "pods": "/api/v1", "events": "/api/v1", "services": "/api/v1", "deployments": "/apis/apps/v1", "statefulsets": "/apis/apps/v1", "daemonsets": "/apis/apps/v1", "jobs": "/apis/batch/v1", "cronjobs": "/apis/batch/v1", "ingresses": "/apis/networking.k8s.io/v1"}

var clusterPaths = map[string]string{
	"nodes":          "/api/v1/nodes",
	"namespaces":     "/api/v1/namespaces",
	"nodemetrics":    "/apis/metrics.k8s.io/v1beta1/nodes",
	"storageclasses": "/apis/storage.k8s.io/v1/storageclasses",
	"clusterclaims":  "/api/v1/persistentvolumeclaims",
}

func (h handler) resource(c *gin.Context) (any, error) {
	v, e := h.load(c, c.Param("id"))
	if e != nil {
		return nil, e
	}
	kind, ns, name := c.Param("kind"), c.Query("ns"), c.Query("name")
	if kind == "monitorimages" {
		return v.monitorImages(c.Request.Context())
	}
	if kind == "vmhistory" {
		return v.vmHistory(c.Request.Context(), ns, name, c.Query("minutes"), c.Query("scope"), c.Query("incident"))
	}
	if kind == "version" {
		return version(c, v)
	}
	if kind == "files" {
		return h.fileList(c, v)
	}
	if kind == "fileread" {
		return h.fileRead(c, v)
	}
	patch := c.Request.Method == "PATCH"
	if patch {
		kind = c.Param("kind")
		if kind != "deployments" && kind != "statefulsets" && kind != "daemonsets" {
			return nil, errors.New("该资源类型不支持变更操作")
		}
		ns = c.Param("ns")
		name = c.Param("name")
	}
	logs := kind == "logs"
	if logs {
		kind = "pods"
	}
	path, global := clusterPaths[kind]
	// 节点详情只允许固定选择器，避免跨空间拉取无关资源。
	switch kind {
	case "nodeinfo", "nodeusage", "nodepods", "nodeevents":
		if !valid.MatchString(name) {
			return nil, errors.New("节点名称无效")
		}
		global = true
		switch kind {
		case "nodeinfo":
			path = "/api/v1/nodes/" + name
		case "nodeusage":
			path = "/apis/metrics.k8s.io/v1beta1/nodes/" + name
		case "nodepods":
			path = "/api/v1/pods?fieldSelector=spec.nodeName%3D" + name
		case "nodeevents":
			path = "/api/v1/events?fieldSelector=involvedObject.kind%3DNode%2CinvolvedObject.name%3D" + name
		}
	}
	if !global {
		base, ok := paths[kind]
		if !ok || ns != "" && !valid.MatchString(ns) {
			return nil, errors.New("资源或命名空间无效")
		}
		if ns == "" {
			ns = "default"
		}
		path = base + "/namespaces/" + ns
		if kind == "podmetrics" {
			kind = "pods"
		}
		path += "/" + kind
	}
	if !patch && !logs && !global && name != "" {
		if !valid.MatchString(name) || kind == "secrets" {
			return nil, errors.New("资源名称或类型无效")
		}
		path += "/" + name
	}
	if kind == "events" && name == "" && c.Query("podUID") != "" {
		uid := c.Query("podUID")
		if !valid.MatchString(uid) {
			return nil, errors.New("Pod UID 无效")
		}
		path += "?fieldSelector=involvedObject.uid%3D" + uid
	}
	body := ""
	if patch || logs {
		if !valid.MatchString(name) || ns == "" {
			return nil, errors.New("请指定资源名称和命名空间")
		}
		path += "/" + name
		if logs {
			container := c.Query("container")
			if !valid.MatchString(container) {
				return nil, errors.New("容器名无效")
			}
			logPath := path + "/log?tailLines=300&limitBytes=1048576&container=" + container
			if c.Query("previous") == "true" {
				logPath += "&previous=true&timestamps=true"
			}
			b, e := v.request(c.Request.Context(), logPath, "")
			return string(b), e
		}
		var in struct {
			ImageChange
			Replicas *int
			Version  string
			Revision *int64
			UID      string
			Preview  bool
		}
		if c.ShouldBindJSON(&in) != nil || in.Version == "" {
			return nil, errors.New("缺少资源版本")
		}
		action := c.Param("action")
		if action == "image" {
			return true, v.replaceImage(c.Request.Context(), path, in.UID, in.Version, in.ImageChange, in.Preview)
		}
		if action == "rollback" {
			if in.Revision == nil || *in.Revision <= 0 {
				return nil, errors.New("缺少要切换到的历史版本号")
			}
			if e := rollbackWorkload(c.Request.Context(), v, kind, ns, name, *in.Revision, in.Version, in.UID, in.Preview); e != nil {
				return nil, e
			}
			return true, nil
		}
		spec := gin.H{}
		switch action {
		case "scale":
			if kind == "daemonsets" {
				return nil, errors.New("DaemonSet 不支持副本数调整")
			}
			if in.Replicas == nil || *in.Replicas < 0 {
				return nil, errors.New("副本数无效")
			}
			spec["replicas"] = *in.Replicas
		case "restart":
			spec["template"] = gin.H{"metadata": gin.H{"annotations": gin.H{"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339Nano)}}}
		default:
			return nil, errors.New("操作无效")
		}
		meta := gin.H{"resourceVersion": in.Version}
		if in.UID != "" {
			meta["uid"] = in.UID
		}
		if in.Preview {
			path += "?dryRun=All"
		}
		data, _ := json.Marshal(gin.H{"metadata": meta, "spec": spec})
		body = string(data)
	}
	b, e := v.request(c.Request.Context(), path, body)
	if e != nil {
		return nil, e
	}
	if patch {
		return true, nil
	}
	if !json.Valid(b) {
		return nil, errors.New("集群返回格式错误")
	}
	if kind == "secrets" {
		// 返回 Secret 键值与类型供界面查看；注解可能包含完整 Secret，仍不返回。
		var list struct {
			Metadata struct {
				ResourceVersion string `json:"resourceVersion"`
			} `json:"metadata"`
			Items []struct {
				Metadata struct {
					Name      string `json:"name"`
					Namespace string `json:"namespace"`
					Created   string `json:"creationTimestamp"`
					UID       string `json:"uid"`
				}
				Type string            `json:"type"`
				Data map[string]string `json:"data"`
			}
		}
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, errors.New("Secret 列表解析失败")
		}
		items := make([]gin.H, 0, len(list.Items))
		for _, s := range list.Items {
			items = append(items, gin.H{"metadata": s.Metadata, "type": s.Type, "keyCount": len(s.Data), "data": s.Data})
		}
		return gin.H{"items": items, "metadata": list.Metadata}, nil
	}
	return json.RawMessage(b), nil
}
