package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gin-gonic/gin"
)

type uninstallRequest struct {
	Preview       bool
	Confirm, Plan string
}

func (h handler) uninstallMonitoring(c *gin.Context) (any, error) {
	var in uninstallRequest
	if c.ShouldBindJSON(&in) != nil || (!in.Preview && (in.Confirm != monitorNS || in.Plan == "")) {
		return nil, errors.New("请先预检并确认卸载监控套件")
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	defer cancel()
	return v.removeMonitor(ctx, in)
}

func (v connection) removeMonitor(ctx context.Context, in uninstallRequest) (object, error) {
	type target struct {
		Path, UID string
		version   string
	}
	targets := []target{}
	names, skipped := []string{}, []string{}
	// The server alone defines the deletion scope. Remove workloads before their dependencies.
	resources := monitorPlan("")
	for i := len(resources) - 1; i >= 0; i-- {
		r := resources[i]
		kind := str(r.body["kind"])

		name := str(obj(r.body["metadata"])["name"])
		path := r.path + "/" + name
		label := kind + "/" + name
		raw, err := v.request(ctx, path, "")
		if errors.Is(err, apiStatus(404)) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("无法核对 %s：%w", label, err)
		}
		var live object
		if json.Unmarshal(raw, &live) != nil {
			return nil, fmt.Errorf("无法解析 %s", label)
		}
		m := obj(live["metadata"])
		// 升级兼容：只校验受管归属与对象身份，不要求清单指纹与最新版本完全一致，
		// 这样旧版套件升级后仍可完整卸载（规则/渠道等用户配置已写入受管资源）。
		if obj(m["labels"])["app.kubernetes.io/managed-by"] != "infra-ops" || m["name"] != name || str(m["namespace"]) != str(obj(r.body["metadata"])["namespace"]) {
			return nil, fmt.Errorf("%s 归属不匹配，已阻止整套卸载", label)
		}
		if kind == "Namespace" {
			if _, ok := m["uid"].(string); !ok {
				return nil, fmt.Errorf("%s 缺少 UID，已阻止整套卸载", label)
			}
		}
		if m["deletionTimestamp"] != nil {
			skipped = append(skipped, label+" · 正在删除")
			continue
		}
		uid, rv := str(m["uid"]), str(m["resourceVersion"])
		if uid == "" || rv == "" {
			return nil, fmt.Errorf("%s 缺少 UID 或资源版本", label)
		}
		names = append(names, label)
		targets = append(targets, target{path, uid, rv})
	}
	impact, err := v.removalImpact(ctx, names)
	if err != nil {
		return nil, err
	}
	// Bind confirmation to the exact object identities, allowing status-only updates.
	snapshot, _ := json.Marshal(targets)
	token := revision(append([]byte("purge-namespace:"), snapshot...))
	if !in.Preview && (in.Confirm != monitorNS || in.Plan != token || len(targets) == 0) {
		return nil, errors.New("套件资源已变化，请重新预检")
	}
	for _, dry := range []bool{true, false} {
		if !dry && in.Preview {
			break
		}
		for i, t := range targets {
			path := t.Path
			if dry {
				path += "?dryRun=All"
			}
			body, _ := json.Marshal(object{"kind": "DeleteOptions", "apiVersion": "v1", "propagationPolicy": "Background", "preconditions": object{"uid": t.UID, "resourceVersion": t.version}})
			s, err := v.openMethod(ctx, "DELETE", path, string(body))
			if err != nil {
				if dry {
					return nil, fmt.Errorf("%s 卸载预检失败，未执行删除：%w", names[i], err)
				}
				return nil, fmt.Errorf("%s 卸载失败，已提交 %d / %d 项，请重新预检剩余资源：%w", names[i], i, len(targets), err)
			}
			s.Close()
		}
	}
	return object{"impact": impact, "plan": token, "names": names, "skipped": skipped}, nil
}
