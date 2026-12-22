package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"
	"k8s.io/apimachinery/pkg/api/resource"
)

type operationInput struct {
	Kind, Namespace, Name, UID, Version, Key, Value, Effect string
	Preview, Remove                                         bool
	Index                                                   int
}
type object = map[string]any

func obj(v any) object { m, _ := v.(object); return m }
func arr(v any) []any  { a, _ := v.([]any); return a }
func str(v any) string { s, _ := v.(string); return s }

func (h handler) operation(c *gin.Context) (any, error) {
	var in operationInput
	if c.ShouldBindJSON(&in) != nil || !valid.MatchString(in.Name) || in.Version == "" || in.UID == "" {
		return nil, errors.New("缺少对象版本或标识")
	}
	v, e := h.load(c, c.Param("id"))
	if e != nil {
		return nil, e
	}
	return runOperation(c.Request.Context(), v, c.Param("action"), in)
}

func runOperation(ctx context.Context, v connection, action string, in operationInput) (any, error) {
	k, ns := in.Kind, in.Namespace
	base, ok := paths[k]
	path := base + "/namespaces/" + ns + "/" + k + "/" + in.Name
	if k == "nodes" {
		path = "/api/v1/nodes/" + in.Name
		ns = ""
	} else if !ok || !valid.MatchString(ns) || k == "secrets" {
		return nil, errors.New("资源范围无效")
	}
	raw, e := v.request(ctx, path, "")
	if e != nil {
		return nil, e
	}
	var current object
	if json.Unmarshal(raw, &current) != nil {
		return nil, errors.New("读取对象失败")
	}
	meta, spec := obj(current["metadata"]), obj(current["spec"])
	if meta["uid"] != in.UID || meta["resourceVersion"] != in.Version {
		return nil, errors.New("对象已变更，请刷新后重新确认")
	}
	if action == "schedule" && k == "cronjobs" {
		zone := str(spec["timeZone"])
		if zone == "" || zone == "Local" {
			return nil, errors.New("未指定时区，无法确定控制器本地时间")
		}
		loc, err := time.LoadLocation(zone)
		if err != nil {
			return nil, err
		}
		plan, err := cron.ParseStandard(str(spec["schedule"]))
		if err != nil {
			return nil, err
		}
		next := time.Now().In(loc)
		times := []string{}
		for i := 0; i < 3; i++ {
			next = plan.Next(next)
			if next.IsZero() {
				break
			}
			times = append(times, next.Format(time.RFC3339))
		}
		return times, nil
	}
	method, verb, sub := "PATCH", "patch", ""
	group := strings.Split(strings.TrimPrefix(base, "/apis/"), "/")[0]
	if base == "/api/v1" || k == "nodes" {
		group = ""
	}
	patch := object{}
	body := object{"metadata": object{"resourceVersion": in.Version, "uid": in.UID}, "spec": patch}
	bad := errors.New("不支持的操作或参数")
	switch {
	case k == "nodes" && action == "cordon":
		patch["unschedulable"] = spec["unschedulable"] != true
	case k == "nodes" && action == "label" && in.Key != "":
		var value any = in.Value
		if in.Remove {
			value = nil
		}
		body = object{"metadata": object{"resourceVersion": in.Version, "labels": object{in.Key: value}}}
	case k == "nodes" && action == "taint" && in.Key != "":
		if in.Effect != "NoSchedule" && in.Effect != "PreferNoSchedule" && in.Effect != "NoExecute" {
			return nil, bad
		}
		list := []any{}
		for _, t := range arr(spec["taints"]) {
			if obj(t)["key"] != in.Key || obj(t)["effect"] != in.Effect {
				list = append(list, t)
			}
		}
		if !in.Remove {
			list = append(list, object{"key": in.Key, "value": in.Value, "effect": in.Effect})
		}
		patch["taints"] = list
	case k == "pods" && action == "evict":
		if spec["nodeName"] != in.Value || !valid.MatchString(in.Value) || meta["deletionTimestamp"] != nil {
			return nil, bad
		}
		nodeData, err := v.request(ctx, "/api/v1/nodes/"+in.Value, "")
		if err != nil {
			return nil, err
		}
		var node object
		if json.Unmarshal(nodeData, &node) != nil || obj(node["spec"])["unschedulable"] != true {
			return nil, errors.New("节点尚未禁止调度，停止驱逐")
		}
		owned := false
		for _, r := range arr(meta["ownerReferences"]) {
			if obj(r)["controller"] == true {
				owned = obj(r)["kind"] != "DaemonSet" && obj(r)["kind"] != "Node"
			}
		}
		if !owned || obj(meta["annotations"])["kubernetes.io/config.mirror"] != nil {
			return nil, errors.New("跳过镜像、DaemonSet 或非托管 Pod")
		}
		for _, vol := range arr(spec["volumes"]) {
			if obj(vol)["emptyDir"] != nil || obj(vol)["hostPath"] != nil {
				return nil, errors.New("检测到本地数据，停止驱逐")
			}
		}
		method, verb, sub = "POST", "create", "eviction"
		path += "/eviction"
		body = object{"apiVersion": "policy/v1", "kind": "Eviction", "metadata": object{"name": in.Name, "namespace": ns}, "deleteOptions": object{"preconditions": object{"uid": in.UID, "resourceVersion": in.Version}}}
	case (k == "jobs" || k == "cronjobs") && action == "suspend":
		patch["suspend"] = spec["suspend"] != true
	case (k == "jobs" || k == "cronjobs") && action == "run":
		tmpl := current
		if k == "cronjobs" {
			tmpl = obj(spec["jobTemplate"])
		}
		job := obj(tmpl["spec"])
		if job == nil || job["manualSelector"] == true {
			return nil, bad
		}
		delete(job, "selector")
		delete(job, "suspend")
		labels := obj(obj(obj(job["template"])["metadata"])["labels"])
		for _, key := range []string{"controller-uid", "job-name", "batch.kubernetes.io/controller-uid", "batch.kubernetes.io/job-name"} {
			delete(labels, key)
		}
		if !valid.MatchString(in.Value) || !strings.HasPrefix(in.Value, strings.TrimRight(in.Name[:min(len(in.Name), 42)], ".-")+"-manual-") || len(in.Value) > 63 {
			return nil, bad
		}
		method, verb, k = "POST", "create", "jobs"
		path = "/apis/batch/v1/namespaces/" + ns + "/jobs"
		body = object{"kind": "Job", "apiVersion": "batch/v1", "metadata": object{"name": in.Value, "namespace": ns, "labels": obj(tmpl["metadata"])["labels"]}, "spec": job}
	case k == "configmaps" && action == "config" && in.Key != "" && current["immutable"] != true:
		if _, ok := obj(current["data"])[in.Key]; !ok {
			return nil, bad
		}
		body = object{"metadata": body["metadata"], "data": object{in.Key: in.Value}}
	case k == "persistentvolumeclaims" && action == "expand":
		old, err := resource.ParseQuantity(str(obj(obj(spec["resources"])["requests"])["storage"]))
		size, err2 := resource.ParseQuantity(in.Value)
		sc := str(spec["storageClassName"])
		if err != nil || err2 != nil || size.Cmp(old) <= 0 || !valid.MatchString(sc) {
			return nil, errors.New("容量必须大于原申请量且指定存储类")
		}
		b, err := v.request(ctx, clusterPaths["storageclasses"]+"/"+sc, "")
		if err != nil {
			return nil, err
		}
		var class object
		if json.Unmarshal(b, &class) != nil || class["allowVolumeExpansion"] != true {
			return nil, errors.New("存储类未允许扩容")
		}
		patch["resources"] = object{"requests": object{"storage": size.String()}}
	case k == "services" && action == "selector" && in.Key != "":
		patch["selector"] = object{in.Key: in.Value}
	case k == "services" && action == "port":
		ports := arr(spec["ports"])
		if in.Index < 0 || in.Index >= len(ports) {
			return nil, bad
		}
		var port int
		if json.Unmarshal([]byte(in.Value), &port) != nil || port < 1 || port > 65535 {
			return nil, bad
		}
		obj(ports[in.Index])["port"] = port
		patch["ports"] = ports
	case k == "ingresses" && action == "host" && in.Value != "":
		rules := arr(spec["rules"])
		if in.Index < 0 || in.Index >= len(rules) {
			return nil, bad
		}
		for i, r := range rules {
			if i != in.Index && obj(r)["host"] == in.Value {
				return nil, errors.New("存在同名域名规则")
			}
		}
		obj(rules[in.Index])["host"] = in.Value
		patch["rules"] = rules
	default:
		return nil, bad
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	access := "未知"
	if in.Preview {
		attrs := object{"verb": verb, "group": group, "resource": k, "namespace": ns, "subresource": sub}
		if verb != "create" || sub != "" {
			attrs["name"] = in.Name
		}
		review, _ := json.Marshal(object{"apiVersion": "authorization.k8s.io/v1", "kind": "SelfSubjectAccessReview", "spec": object{"resourceAttributes": attrs}})
		stream, err := v.openMethod(ctx, "POST", "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", string(review))
		if err == nil {
			defer stream.Close()
			var result struct{ Status struct{ Allowed bool } }
			if json.NewDecoder(stream).Decode(&result) == nil {
				if !result.Status.Allowed {
					return nil, errors.New("当前连接无此操作权限")
				}
				access = "允许"
			}
		}
		path += "?dryRun=All"
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	stream, err := v.openMethod(ctx, method, path, string(data))
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	_, err = io.Copy(io.Discard, stream)
	return object{"access": access, "preview": in.Preview}, err
}
