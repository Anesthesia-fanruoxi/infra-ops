package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

type ownerRef struct {
	UID        string `json:"uid"`
	Controller *bool  `json:"controller"`
}

func ownedBy(refs []ownerRef, uid string) bool {
	for _, o := range refs {
		if o.UID == uid && (o.Controller == nil || *o.Controller) {
			return true
		}
	}
	return false
}

// rollbackWorkload 把工作负载的 Pod 模板切换回指定修订号对应的历史模板。
// Deployment 从 ReplicaSet 取模板，StatefulSet / DaemonSet 从 ControllerRevision 取模板。
func rollbackWorkload(ctx context.Context, v connection, kind, ns, name string, revision int64, version, uid string, preview bool) error {
	base := "/apis/apps/v1/namespaces/" + ns
	raw, err := v.request(ctx, base+"/"+kind+"/"+name, "")
	if err != nil {
		return err
	}
	var cur struct {
		Spec     struct{ Template object }
		Metadata struct {
			UID             string `json:"uid"`
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
	}
	if json.Unmarshal(raw, &cur) != nil || cur.Metadata.UID == "" {
		return errors.New("读取当前工作负载失败")
	}
	if cur.Metadata.ResourceVersion != version || (uid != "" && cur.Metadata.UID != uid) {
		return errors.New("资源已变更，请刷新后重新比较")
	}
	var template json.RawMessage
	switch kind {
	case "deployments":
		template, err = deploymentTemplate(ctx, v, base, cur.Metadata.UID, revision)
	case "statefulsets", "daemonsets":
		template, err = revisionTemplate(ctx, v, base, cur.Metadata.UID, revision)
	default:
		err = errors.New("该资源类型不支持切换历史版本")
	}
	if err != nil {
		return err
	}
	if len(template) == 0 {
		return fmt.Errorf("未找到版本 #%d 对应的 Pod 模板", revision)
	}
	var historical object
	if json.Unmarshal(template, &historical) != nil || historical == nil {
		return errors.New("历史模板无效")
	}
	restoreTemplate(cur.Spec.Template, historical)
	patch, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": cur.Metadata.ResourceVersion},
		"spec":     map[string]any{"template": historical},
	})
	path := base + "/" + kind + "/" + name
	if preview {
		path += "?dryRun=All"
	}
	_, err = v.request(ctx, path, string(patch))
	return err
}

func deploymentTemplate(ctx context.Context, v connection, base, uid string, revision int64) (json.RawMessage, error) {
	raw, err := v.request(ctx, base+"/replicasets", "")
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []struct {
			Metadata struct {
				DeletionTimestamp string            `json:"deletionTimestamp"`
				Annotations       map[string]string `json:"annotations"`
				OwnerReferences   []ownerRef        `json:"ownerReferences"`
			} `json:"metadata"`
			Spec struct {
				Template json.RawMessage `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil, errors.New("副本集列表解析失败")
	}
	want := strconv.FormatInt(revision, 10)
	for i := range list.Items {
		it := &list.Items[i]
		if it.Metadata.DeletionTimestamp != "" ||
			it.Metadata.Annotations["deployment.kubernetes.io/revision"] != want ||
			!ownedBy(it.Metadata.OwnerReferences, uid) ||
			len(it.Spec.Template) == 0 {
			continue
		}
		return stripPodHash(it.Spec.Template)
	}
	return nil, fmt.Errorf("未找到修订号 #%d 的副本集，可能已被清理", revision)
}

func revisionTemplate(ctx context.Context, v connection, base, uid string, revision int64) (json.RawMessage, error) {
	raw, err := v.request(ctx, base+"/controllerrevisions", "")
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []struct {
			Metadata struct {
				DeletionTimestamp string     `json:"deletionTimestamp"`
				OwnerReferences   []ownerRef `json:"ownerReferences"`
			} `json:"metadata"`
			Revision int64           `json:"revision"`
			Data     json.RawMessage `json:"data"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil, errors.New("版本历史列表解析失败")
	}
	for i := range list.Items {
		it := &list.Items[i]
		if it.Metadata.DeletionTimestamp != "" || it.Revision != revision || !ownedBy(it.Metadata.OwnerReferences, uid) || len(it.Data) == 0 {
			continue
		}
		var data struct {
			Spec struct {
				Template json.RawMessage `json:"template"`
			} `json:"spec"`
			Template json.RawMessage `json:"template"`
		}
		if json.Unmarshal(it.Data, &data) != nil {
			continue
		}
		if len(data.Spec.Template) > 0 {
			return data.Spec.Template, nil
		}
		if len(data.Template) > 0 {
			return data.Template, nil
		}
	}
	return nil, fmt.Errorf("未找到修订号 #%d 的历史模板，可能已被清理", revision)
}

// stripPodHash 去掉副本集模板里的 pod-template-hash，交给 Deployment 控制器按新模板重新计算。
func stripPodHash(raw json.RawMessage) (json.RawMessage, error) {
	var t map[string]any
	if json.Unmarshal(raw, &t) != nil {
		return nil, errors.New("历史 Pod 模板格式无效")
	}
	if md, ok := t["metadata"].(map[string]any); ok {
		if labels, ok := md["labels"].(map[string]any); ok {
			delete(labels, "pod-template-hash")
		}
	}
	return json.Marshal(t)
}

// JSON Merge Patch 必须显式删除当前模板中多出来的键，避免残留旧探针、注解等配置。
func restoreTemplate(current, target object) {
	delete(target, "$patch")
	for key, value := range current {
		next, exists := target[key]
		if !exists {
			target[key] = nil
			continue
		}
		if nested := obj(next); nested != nil {
			restoreTemplate(obj(value), nested)
		}
	}
}
