package k8s

import (
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/gin-gonic/gin"
)

func runtimePath(kind, ns, name, rv string) string {
	if rv == "" || len(rv) > 512 {
		return ""
	}
	q := url.Values{"watch": {"true"}, "resourceVersion": {rv}, "timeoutSeconds": {"300"}}
	var path string
	switch kind {
	case "nodes", "namespaces", "storageclasses", "clusterclaims":
		path = clusterPaths[kind]
	case "nodepods", "nodeevents":
		if !valid.MatchString(name) {
			return ""
		}
		if kind == "nodepods" {
			path = "/api/v1/pods"
			q.Set("fieldSelector", "spec.nodeName="+name)
		} else {
			path = "/api/v1/events"
			q.Set("fieldSelector", "involvedObject.kind=Node,involvedObject.name="+name)
		}
	case "deployments", "statefulsets", "daemonsets", "pods", "replicasets", "controllerrevisions", "jobs", "cronjobs", "services", "ingresses", "configmaps", "secrets", "persistentvolumeclaims", "events":
		if !valid.MatchString(ns) {
			return ""
		}
		path = paths[kind] + "/namespaces/" + ns + "/" + kind
		if name != "" {
			if !valid.MatchString(name) {
				return ""
			}
			q.Set("fieldSelector", "metadata.name="+name)
		}
	default:
		return ""
	}
	return path + "?" + q.Encode()
}

func (h handler) watchRuntime(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, b)
		c.Writer.Flush()
	}
	path := runtimePath(c.Query("resource"), c.Query("ns"), c.Query("name"), c.Query("rv"))
	if path == "" {
		send("fault", "订阅参数无效")
		return
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		send("fault", err.Error())
		return
	}
	stream, err := v.open(c.Request.Context(), path, "")
	if err != nil {
		send("fault", err.Error())
		return
	}
	defer stream.Close()
	send("connected", true)
	dec := json.NewDecoder(stream)
	for c.Request.Context().Err() == nil {
		var event struct {
			Type   string          `json:"type"`
			Object json.RawMessage `json:"object"`
		}
		if err := dec.Decode(&event); err != nil {
			send("ended", true)
			return
		}
		switch event.Type {
		case "ADDED", "MODIFIED", "DELETED":
			if c.Query("resource") == "secrets" {
				send("invalidate", true)
				return
			}
			send("delta", event)
		case "ERROR":
			send("fault", "订阅失效，正在重新同步")
			return
		}
	}
}
