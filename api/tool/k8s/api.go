package k8s

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gin-gonic/gin"
	"infra-ops/common/crypto"
	"infra-ops/common/resp"
	"infra-ops/store"
	"regexp"
	"strings"
	"time"
)

type handler struct{ key *crypto.Service }
type cluster struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Revision string `json:"revision"`
}

func revision(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func Register(g *gin.RouterGroup, key *crypto.Service) {
	h := handler{key}
	g.GET("", wrap(h.list))
	g.POST("", wrap(h.save))
	g.DELETE("/:id", wrap(h.remove))
	g.GET("/:id/:kind", wrap(h.resource))
	g.PATCH("/:id/deployments/:ns/:name/:action", wrap(h.resource))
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
var paths = map[string]string{"persistentvolumeclaims": "/api/v1", "podmetrics": "/apis/metrics.k8s.io/v1beta1", "namespaces": "/api/v1", "pods": "/api/v1", "events": "/api/v1", "services": "/api/v1", "deployments": "/apis/apps/v1", "statefulsets": "/apis/apps/v1", "daemonsets": "/apis/apps/v1", "jobs": "/apis/batch/v1", "cronjobs": "/apis/batch/v1", "ingresses": "/apis/networking.k8s.io/v1"}

func (h handler) resource(c *gin.Context) (any, error) {
	v, e := h.load(c, c.Param("id"))
	if e != nil {
		return nil, e
	}
	kind, ns, name := c.Param("kind"), c.Query("ns"), c.Query("name")
	if kind == "version" {
		return version(c, v)
	}
	patch := c.Request.Method == "PATCH"
	if patch {
		kind = "deployments"
		ns = c.Param("ns")
		name = c.Param("name")
	}
	logs := kind == "logs"
	if logs {
		kind = "pods"
	}
	path, ok := paths[kind]
	if !ok || ns != "" && !valid.MatchString(ns) {
		return nil, errors.New("资源或命名空间无效")
	}
	if kind != "namespaces" {
		if ns == "" {
			ns = "default"
		}
		path += "/namespaces/" + ns
	}
	if kind == "podmetrics" {
		kind = "pods"
	}
	path += "/" + kind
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
			b, e := v.request(c.Request.Context(), path+"/log?tailLines=300&limitBytes=1048576&container="+container, "")
			return string(b), e
		}
		var in struct {
			Replicas *int
			Version  string
		}
		if c.ShouldBindJSON(&in) != nil || in.Version == "" {
			return nil, errors.New("缺少资源版本")
		}
		spec := gin.H{}
		switch c.Param("action") {
		case "scale":
			if in.Replicas == nil || *in.Replicas < 0 {
				return nil, errors.New("副本数无效")
			}
			spec["replicas"] = *in.Replicas
		case "restart":
			spec["template"] = gin.H{"metadata": gin.H{"annotations": gin.H{"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339Nano)}}}
		default:
			return nil, errors.New("操作无效")
		}
		data, _ := json.Marshal(gin.H{"metadata": gin.H{"resourceVersion": in.Version}, "spec": spec})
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
	return json.RawMessage(b), nil
}
