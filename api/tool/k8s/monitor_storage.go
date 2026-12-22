package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type monitorSCInput struct {
	Name, Type, Address, Confirm string
	MountPath                    string
	Image                        string
	pull                         *monitorApplyOptions
	Preview                      bool
}

func (h handler) createMonitorSC(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	var in monitorSCInput
	if c.ShouldBindJSON(&in) != nil || (!in.Preview && in.Confirm != in.Name) {
		return nil, errors.New("请确认新存储类名称")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	defer cancel()
	if in.Image != "" {
		return nil, errors.New("独立创建使用内置官方镜像")
	}
	return v.provisionMonitorSC(ctx, in)
}

const scComponent = "nfs-subdir-external-provisioner"
const scImage = "registry.k8s.io/sig-storage/nfs-subdir-external-provisioner:v4.0.2"
const scOwner = "infra-ops.io/storage-plan"

func validStorageDNS(name string) bool {
	if len(name) > 253 {
		return false
	}
	for _, part := range strings.Split(name, ".") {
		if len(part) > 63 || !valid.MatchString(part) {
			return false
		}
	}
	return true
}

func splitNFSAddress(address string) (string, string, error) {
	server, dir, ok := strings.Cut(strings.TrimSpace(address), "/")
	server = strings.TrimSuffix(server, ":")
	dir = "/" + dir
	if dir != "/" && dir != "//" {
		dir = strings.TrimSuffix(dir, "/")
	}
	if !ok || (net.ParseIP(server) == nil && !validStorageDNS(server)) || strings.HasPrefix(dir, "//") || path.Clean(dir) != dir || strings.ContainsAny(dir, " \t\r\n:\\") || len(dir) > 4096 {
		return "", "", errors.New("请填写 NFS 主机或 NAS 挂载域名和绝对路径，例如 172.16.0.13:/data/storageclass")
	}
	return server, dir, nil
}

func (in monitorSCInput) shareAddress() string {
	if in.MountPath == "" {
		return in.Address
	}
	return strings.TrimSpace(in.Address) + ":" + strings.TrimSpace(in.MountPath)
}
func (in monitorSCInput) provisionerImage() string {
	if in.Image != "" {
		return in.Image
	}
	return scImage
}
func monitorSCPlan(in monitorSCInput) ([]monitorResource, error) {
	if !validStorageDNS(in.Name) {
		return nil, errors.New("SC 名称请使用小写字母、数字、连字符或点，首尾须为字母或数字")
	}
	var plan []monitorResource
	add := func(api, kind, collection, name, ns string, b object) {
		prefix := "/apis/" + api
		if api == "v1" {
			prefix = "/api/v1"
		}
		m := object{"name": name, "labels": object{"app.kubernetes.io/managed-by": "infra-ops"}}
		if ns != "" {
			m["namespace"] = ns
			prefix += "/namespaces/" + ns
		}
		b["apiVersion"] = api
		b["kind"] = kind
		b["metadata"] = m
		plan = append(plan, monitorResource{prefix + "/" + collection, b})
	}
	sc := object{"volumeBindingMode": "Immediate", "reclaimPolicy": "Delete"}
	switch in.Type {
	case "ceph":
		ns, pool, ok := strings.Cut(in.Address, "/")
		if !ok || strings.Contains(ns, ".") || !validStorageDNS(ns) || !validStorageDNS(pool) {
			return nil, errors.New("Ceph 地址请填写 Rook 命名空间/块存储池，例如 rook-ceph/replicapool")
		}
		sc["provisioner"] = ns + ".rbd.csi.ceph.com"
		sc["allowVolumeExpansion"] = true
		sc["reclaimPolicy"] = "Retain"
		params := object{"clusterID": ns, "pool": pool, "imageFormat": "2", "imageFeatures": "layering", "csi.storage.k8s.io/fstype": "ext4"}
		for _, purpose := range []string{"provisioner", "controller-expand", "controller-publish", "node-stage", "node-publish"} {
			key := "csi.storage.k8s.io/" + purpose + "-secret-"
			secret := "rook-csi-rbd-provisioner"
			if strings.HasPrefix(purpose, "node-") {
				secret = "rook-csi-rbd-node"
			}
			params[key+"name"] = secret
			params[key+"namespace"] = ns
		}
		sc["parameters"] = params
	case "nfs", "nas":
		if in.MountPath != "" && (strings.ContainsAny(in.Address, ":/") || !strings.HasPrefix(in.MountPath, "/")) {
			return nil, errors.New("主机地址请勿带目录，挂载目录须以 / 开头")
		}
		if in.Image != "" && (!imageRef.MatchString(in.Image) || len(in.Image) > 1024 || !strings.HasSuffix(in.Image, "/"+strings.TrimPrefix(scImage, "registry.k8s.io/sig-storage/"))) {
			return nil, errors.New("请使用本次迁移清单中的官方 NFS 供给器镜像")
		}
		server, dir, err := splitNFSAddress(in.shareAddress())
		if err != nil {
			return nil, err
		}
		id := "infra-ops-nfs-" + revision([]byte(in.Name))[:16]
		driver := "infra-ops.io/" + id
		sc["provisioner"] = driver
		sc["mountOptions"] = []string{"hard", "nfsvers=4"}
		sc["parameters"] = object{"archiveOnDelete": "true"}
		const rbac = "rbac.authorization.k8s.io/v1"
		add("v1", "Namespace", "namespaces", id, "", object{})
		add("v1", "ServiceAccount", "serviceaccounts", id, id, object{})
		read := []string{"get", "list", "watch"}
		add(rbac, "ClusterRole", "clusterroles", id, "", object{"rules": []object{
			{"apiGroups": []string{""}, "resources": []string{"nodes"}, "verbs": read},
			{"apiGroups": []string{""}, "resources": []string{"persistentvolumes"}, "verbs": append(read, "create", "delete")},
			{"apiGroups": []string{""}, "resources": []string{"persistentvolumeclaims"}, "verbs": append(read, "update")},
			{"apiGroups": []string{"storage.k8s.io"}, "resources": []string{"storageclasses"}, "verbs": read},
			{"apiGroups": []string{""}, "resources": []string{"events"}, "verbs": []string{"create", "update", "patch"}},
		}})
		add(rbac, "Role", "roles", id, id, object{"rules": []object{{"apiGroups": []string{""}, "resources": []string{"endpoints"}, "verbs": append(read, "create", "update", "patch")}}})
		for _, kind := range []string{"Role", "ClusterRole"} {
			ns := id
			if kind == "ClusterRole" {
				ns = ""
			}
			add(rbac, kind+"Binding", strings.ToLower(kind)+"bindings", id, ns, object{
				"subjects": []object{{"kind": "ServiceAccount", "name": id, "namespace": id}},
				"roleRef":  object{"apiGroup": "rbac.authorization.k8s.io", "name": id, "kind": kind},
			})
		}
		labels := object{"app": id}
		container := object{"name": "nfs-provisioner", "image": in.provisionerImage(),
			"resources":       object{"requests": object{"cpu": "50m", "memory": "64Mi"}, "limits": object{"cpu": "200m", "memory": "256Mi"}},
			"securityContext": object{"allowPrivilegeEscalation": false, "capabilities": object{"drop": []string{"ALL"}}},
			"env":             []object{{"name": "PROVISIONER_NAME", "value": driver}, {"name": "NFS_SERVER", "value": server}, {"name": "NFS_PATH", "value": dir}},
			"volumeMounts":    []object{{"name": "share", "mountPath": "/persistentvolumes"}},
		}
		pod := object{"serviceAccountName": id, "nodeSelector": object{"kubernetes.io/os": "linux"}, "containers": []object{container},
			"volumes": []object{{"name": "share", "nfs": object{"server": server, "path": dir}}}}
		if in.pull != nil && in.pull.PullSecretName != "" {
			secret, ok, err := registryPullSecretResource(*in.pull)
			if err != nil || !ok {
				return nil, errors.New("无法生成供给器拉取凭据")
			}
			obj(secret.body["metadata"])["namespace"] = id
			secret.path = "/api/v1/namespaces/" + id + "/secrets"
			plan = append(plan, secret)
			pod["imagePullSecrets"] = []object{{"name": in.pull.PullSecretName}}
		}
		add("apps/v1", "Deployment", "deployments", id, id, object{"spec": object{"replicas": 1, "strategy": object{"type": "Recreate"},
			"selector": object{"matchLabels": labels}, "template": object{"metadata": object{"labels": labels}, "spec": pod}}})
	default:
		return nil, errors.New("请选择 NFS、Ceph 或 NAS")
	}
	add("storage.k8s.io/v1", "StorageClass", "storageclasses", in.Name, "", sc)
	return plan, nil
}

func (v connection) provisionMonitorSC(ctx context.Context, in monitorSCInput) (object, error) {
	plan, err := monitorSCPlan(in)
	if err != nil {
		return nil, err
	}
	sc := plan[len(plan)-1].body
	result := object{"storageClass": sc}
	if in.Type == "ceph" {
		p := obj(sc["parameters"])
		if _, err = v.request(ctx, "/apis/storage.k8s.io/v1/csidrivers/"+str(sc["provisioner"]), ""); err != nil {
			return nil, fmt.Errorf("无法确认 Rook RBD 驱动：%w", err)
		}
		if _, err = v.request(ctx, "/apis/ceph.rook.io/v1/namespaces/"+str(p["clusterID"])+"/cephblockpools/"+str(p["pool"]), ""); err != nil {
			return nil, fmt.Errorf("无法确认 CephBlockPool：%w", err)
		}
	} else {
		result["namespace"] = obj(plan[0].body["metadata"])["name"]
		result["image"] = in.provisionerImage()
		server, dir, _ := splitNFSAddress(in.shareAddress())
		result["address"] = server + ":" + dir
	}
	// Verify every existing resource before granting any permissions. The SC itself is create-only.
	var pending []monitorResource
	nsMissing := false
	var rows []string
	for _, r := range plan {
		meta := obj(r.body["metadata"])
		kind, name := str(r.body["kind"]), str(meta["name"])
		label := kind + "/" + name
		fingerprint := revision(mustJSONBytes(r.body))
		meta["annotations"] = object{scOwner: fingerprint}
		skip := nsMissing && meta["namespace"] != nil
		if !skip {
			raw, readErr := v.request(ctx, r.path+"/"+name, "")
			if readErr == nil {
				var live object
				if kind == "StorageClass" || json.Unmarshal(raw, &live) != nil {
					return nil, fmt.Errorf("%s 已存在，请改名或直接选用", label)
				}
				m := obj(live["metadata"])
				if m["deletionTimestamp"] != nil || obj(m["annotations"])[scOwner] != fingerprint {
					return nil, fmt.Errorf("%s 冲突，未覆盖原有资源", label)
				}
				rows = append(rows, "保留 "+label)
				continue
			}
			if !errors.Is(readErr, apiStatus(404)) {
				return nil, fmt.Errorf("检查 %s 失败：%w", label, readErr)
			}
			if kind == "Namespace" {
				nsMissing = true
			}
		}
		pending = append(pending, r)
		rows = append(rows, "创建 "+label)
	}
	result["plan"] = rows
	result["newNamespace"] = nsMissing
	post := func(r monitorResource, dry bool) error {
		uri := r.path
		if dry {
			uri += "?dryRun=All"
		}
		stream, e := v.openMethod(ctx, "POST", uri, mustJSON(r.body))
		if e != nil {
			return fmt.Errorf("%s 提交失败：%w", r.body["kind"], e)
		}
		stream.Close()
		return nil
	}
	for _, r := range pending {
		if nsMissing && obj(r.body["metadata"])["namespace"] != nil {
			continue
		}
		if err = post(r, true); err != nil {
			return nil, err
		}
	}
	if in.Preview {
		return result, nil
	}
	if nsMissing {
		if len(pending) == 0 || pending[0].body["kind"] != "Namespace" {
			return nil, errors.New("供给器命名空间清单异常")
		}
		if err = post(pending[0], false); err != nil {
			return nil, err
		}
		pending = pending[1:]
		for _, r := range pending {
			if obj(r.body["metadata"])["namespace"] != nil {
				if err = post(r, true); err != nil {
					return nil, fmt.Errorf("供给器命名空间已创建，准入校验失败：%w", err)
				}
			}
		}
	}
	for i, r := range pending {
		if err = post(r, false); err != nil {
			return nil, fmt.Errorf("已创建 %d 项，未自动删除，可核对后重试。%w", i, err)
		}
	}
	return result, nil
}

// Limit resizing to the suite's single metrics claim. Empty rules revoke access on disable.
func configureExpansion(plan []monitorResource, maxGi int) []monitorResource {
	const rbac = "rbac.authorization.k8s.io/v1"
	rules := []object{}
	if maxGi > 0 {
		rules = append(rules, object{"apiGroups": []string{""}, "resources": []string{"persistentvolumeclaims"}, "resourceNames": []string{"vm-data"}, "verbs": []string{"get", "patch"}})
	}
	for i, r := range plan {
		if r.body["kind"] != "Deployment" || obj(r.body["metadata"])["name"] != "cert-prober" {
			continue
		}
		c := monitorContainer(r)
		c["env"] = append(c["env"].([]object), object{"name": "VM_EXPAND_MAX_GI", "value": fmt.Sprint(maxGi)})
		// Keep the Role and binding namespaced so namespace removal cleans them up.
		var extra []monitorResource
		for _, kind := range []string{"Role", "RoleBinding"} {
			b := object{"apiVersion": rbac, "kind": kind, "metadata": object{"name": "vm-resize", "namespace": monitorNS, "labels": object{"app.kubernetes.io/managed-by": "infra-ops"}}}
			collection := "roles"
			if kind == "Role" {
				b["rules"] = rules
			} else {
				collection = "rolebindings"
				b["roleRef"] = object{"kind": "Role", "name": "vm-resize", "apiGroup": "rbac.authorization.k8s.io"}
				b["subjects"] = []object{{"kind": "ServiceAccount", "name": "cert-prober", "namespace": monitorNS}}
			}
			extra = append(extra, monitorResource{"/apis/" + rbac + "/namespaces/" + monitorNS + "/" + collection, b})
		}
		return append(plan[:i:i], append(extra, plan[i:]...)...)
	}
	return plan
}
