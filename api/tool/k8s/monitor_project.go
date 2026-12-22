package k8s

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

func (h handler) monitorImageProject(c *gin.Context) (any, error) {
	if _, err := h.load(c, c.Param("id")); err != nil {
		return nil, err
	}
	var in struct{ Registry string }
	if c.ShouldBindJSON(&in) != nil {
		return nil, errors.New("请填写目标私仓")
	}
	registry, err := normalizePrivateRegistry(in.Registry)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(registry, "/")
	if len(parts) < 2 {
		return nil, errors.New("请填写仓库域名和项目名，例如 hub.d1hs.com/infra")
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, "https://"+parts[0]+"/api/v2.0/projects/"+parts[1], nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Is-Resource-Name", "true")
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接 Harbor：%w", err)
	}
	defer resp.Body.Close()
	return harborProjectResult(resp.StatusCode, parts[1], resp.Body)
}

func harborProjectResult(status int, name string, body io.Reader) (any, error) {
	var data struct {
		Name   string
		ID     int64 `json:"project_id"`
		Count  *int  `json:"repo_count"`
		Errors []struct{ Code string }
	}
	err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&data)
	switch status {
	case 200:
		if err == nil && data.ID > 0 && data.Name == name {
			msg := "项目 " + name + " 已存在"
			if data.Count != nil {
				msg += fmt.Sprintf(" · %d 个镜像仓库", *data.Count)
			}
			return object{"message": msg + " · 未验证推送权限"}, nil
		}
	case 401, 403:
		return nil, errors.New("Harbor 需要登录或无查看权限，匿名检查无法确认项目是否存在")
	case 404:
		if err == nil && len(data.Errors) > 0 && data.Errors[0].Code == "NOT_FOUND" {
			return nil, fmt.Errorf("Harbor 未找到项目 %s，请核对名称或项目可见性", name)
		}
	}
	return nil, fmt.Errorf("无法确认项目是否存在，请检查 Harbor API 地址（HTTP %d）", status)
}
