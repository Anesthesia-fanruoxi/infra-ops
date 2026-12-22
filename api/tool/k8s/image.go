package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

type ImageChange struct {
	Field     string
	Index     *int
	Container string
	Previous  string
	Image     string
}

var imageRef = regexp.MustCompile(`^(?:[a-zA-Z0-9.-]+(?::[0-9]+)?/)?[a-z0-9]+(?:(?:[._/]|__|-+)[a-z0-9]+)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$`)

func (v connection) replaceImage(ctx context.Context, path, uid, version string, in ImageChange, preview bool) error {
	if uid == "" || version == "" || in.Index == nil || *in.Index < 0 || !valid.MatchString(in.Container) || (in.Field != "containers" && in.Field != "initContainers") {
		return errors.New("目标容器无效")
	}
	if in.Previous == "" || in.Image == in.Previous || len(in.Image) > 1024 || !imageRef.MatchString(in.Image) {
		return errors.New("请填写不同的有效镜像地址，支持标签或 sha256 摘要")
	}
	// Index alone is unsafe if the template changes between preview and submission.
	base := fmt.Sprintf("/spec/template/spec/%s/%d", in.Field, *in.Index)
	body, _ := json.Marshal([]map[string]string{
		{"op": "test", "path": "/metadata/uid", "value": uid},
		{"op": "test", "path": "/metadata/resourceVersion", "value": version},
		{"op": "test", "path": base + "/name", "value": in.Container},
		{"op": "test", "path": base + "/image", "value": in.Previous},
		{"op": "replace", "path": base + "/image", "value": in.Image},
	})
	if preview {
		path += "?dryRun=All"
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	stream, err := v.openWithType(ctx, "PATCH", path, string(body), "application/json-patch+json")
	if err != nil {
		return err
	}
	return stream.Close()
}
