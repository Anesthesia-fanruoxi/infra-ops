// Package nacos 工具-Nacos：连接配置 CRUD，以及命名空间 / 配置的查看与发布。
package nacos

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	requestTimeout = 15 * time.Second
	// 单次响应上限：配置正文一般几十 KB，留 8MB 容忍大配置，避免异常响应把内存吃穿
	maxBodyBytes = 8 << 20
)

// client 一个 Nacos 实例的 HTTP 客户端。
// 鉴权走 Nacos 自带的 accessToken：配置了用户名密码才登录，未开鉴权的实例直接匿名访问。
type client struct {
	base string
	user string
	pass string
	http *http.Client

	mu       sync.Mutex
	token    string
	tokenExp time.Time
}

func newClient(address, username string, password []byte) (*client, error) {
	base, err := normalizeBase(address)
	if err != nil {
		return nil, err
	}
	return &client{
		base: base,
		user: strings.TrimSpace(username),
		pass: string(password),
		http: &http.Client{Timeout: requestTimeout},
	}, nil
}

// normalizeBase 规范接入地址：补 scheme、去尾部斜杠、把控制台地址里的 /nacos 摘掉。
// 使用者经常整段粘贴控制台地址（http://ip:8848/nacos），请求侧统一拼 /nacos，
// 这里不收敛就会变成 /nacos/nacos/...
func normalizeBase(addr string) (string, error) {
	a := strings.TrimSpace(addr)
	if a == "" {
		return "", fmt.Errorf("Nacos 地址不能为空")
	}
	if !strings.Contains(a, "://") {
		a = "http://" + a
	}
	u, err := url.Parse(a)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("Nacos 地址不合法: %s", addr)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("Nacos 地址只支持 http / https: %s", addr)
	}
	p := strings.TrimRight(u.Path, "/")
	p = strings.TrimSuffix(p, "/nacos")
	return u.Scheme + "://" + u.Host + p, nil
}

// ensureToken 按需登录换 accessToken（token 默认 5 小时，提前 1 分钟续期）。
func (c *client) ensureToken(ctx context.Context) error {
	if c.user == "" {
		return nil // 未配置账号：匿名访问（实例通常没开鉴权）
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.tokenExp) {
		return nil
	}
	form := url.Values{"username": {c.user}, "password": {c.pass}}
	body, status, err := c.raw(ctx, http.MethodPost, "/nacos/v1/auth/login", nil, form)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		// 未开鉴权的实例对 login 可能返回 403/404：此时按匿名访问继续，让真正的业务请求说话
		if status == http.StatusForbidden || status == http.StatusNotFound {
			return nil
		}
		return fmt.Errorf("登录失败（HTTP %d）：%s", status, snippet(body))
	}
	var resp struct {
		AccessToken string `json:"accessToken"`
		TokenTTL    int64  `json:"tokenTtl"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.AccessToken == "" {
		return fmt.Errorf("登录响应无法解析：%s", snippet(body))
	}
	ttl := resp.TokenTTL
	if ttl <= 0 {
		ttl = 18000
	}
	c.token = resp.AccessToken
	c.tokenExp = time.Now().Add(time.Duration(ttl)*time.Second - time.Minute)
	return nil
}

func (c *client) invalidate() {
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

// do 执行请求：自动带 accessToken；403 时重登一次（token 过期/实例重置过密钥）。
func (c *client) do(ctx context.Context, method, path string, q url.Values, form url.Values) ([]byte, error) {
	if err := c.ensureToken(ctx); err != nil {
		return nil, err
	}
	if c.token != "" {
		if q == nil {
			q = url.Values{}
		}
		q.Set("accessToken", c.token)
	}
	body, status, err := c.raw(ctx, method, path, q, form)
	if err != nil {
		return nil, err
	}
	if status == http.StatusForbidden && c.user != "" {
		c.invalidate()
		if err := c.ensureToken(ctx); err != nil {
			return nil, err
		}
		if c.token != "" && q != nil {
			q.Set("accessToken", c.token)
		}
		body, status, err = c.raw(ctx, method, path, q, form)
		if err != nil {
			return nil, err
		}
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("Nacos 返回 HTTP %d：%s", status, snippet(body))
	}
	return body, nil
}

func (c *client) raw(ctx context.Context, method, path string, q url.Values, form url.Values) ([]byte, int, error) {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, 0, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("请求 Nacos 失败: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("读取 Nacos 响应失败: %w", err)
	}
	return data, resp.StatusCode, nil
}

// getJSON 请求并把 JSON 解到 out。
func (c *client) getJSON(ctx context.Context, path string, q url.Values, out interface{}) error {
	body, err := c.do(ctx, http.MethodGet, path, q, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("Nacos 响应不是合法 JSON：%s", snippet(body))
	}
	return nil
}

// snippet 错误信息里只带前 300 字符，避免整页 HTML 灌进界面。
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	if s == "" {
		s = "(空响应)"
	}
	return s
}
