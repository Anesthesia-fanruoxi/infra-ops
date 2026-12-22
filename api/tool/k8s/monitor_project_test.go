package k8s

import (
	"strings"
	"testing"
)

func TestHarborProjectResult(t *testing.T) {
	for _, tc := range []struct {
		code       int
		body, want string
	}{
		{200, `{"name":"infra","project_id":6,"repo_count":0}`, "0 个镜像仓库"},
		{200, "<html>", "API 地址"},
		{403, "", "无查看权限"},
		{404, `{"errors":[{"code":"NOT_FOUND"}]}`, "未找到项目"},
		{404, "", "API 地址"},
	} {
		result, err := harborProjectResult(tc.code, "infra", strings.NewReader(tc.body))
		if tc.code == 200 && strings.HasPrefix(tc.body, "{") {
			if err != nil || !strings.Contains(result.(object)["message"].(string), tc.want) {
				t.Fatal(result, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatal(tc, err)
		}
	}
}
