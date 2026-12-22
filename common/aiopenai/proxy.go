package aiopenai

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
)

// systemProxyConfig 从 Windows Internet Settings 读取的代理配置。
type systemProxyConfig struct {
	servers map[string]*url.URL
	bypass  []string
}

func newHTTPTransport() *http.Transport {
	baseline, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		baseline = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	tr := baseline.Clone()
	if hasEnvProxy() {
		tr.Proxy = http.ProxyFromEnvironment
		return tr
	}
	win := loadWindowsProxyConfig()
	if win == nil {
		tr.Proxy = http.ProxyFromEnvironment
		return tr
	}
	rules := append([]string{}, splitProxyRules(noProxyEnv())...)
	rules = append(rules, win.bypass...)
	tr.Proxy = func(req *http.Request) (*url.URL, error) {
		if req.URL == nil {
			return nil, nil
		}
		if shouldBypassProxy(req.URL.Hostname(), req.URL.Port(), rules) {
			return nil, nil
		}
		return win.proxyFor(req.URL.Scheme), nil
	}
	return tr
}

func hasEnvProxy() bool {
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true
		}
	}
	return false
}

func noProxyEnv() string {
	if v := strings.TrimSpace(os.Getenv("no_proxy")); v != "" {
		return v
	}
	return os.Getenv("NO_PROXY")
}

func splitProxyRules(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
}

func parseWindowsProxyServer(raw string) map[string]*url.URL {
	servers := map[string]*url.URL{}
	for _, part := range splitProxyRules(raw) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		scheme := "all"
		host := part
		if idx := strings.Index(part, "="); idx > 0 {
			scheme = strings.ToLower(strings.TrimSpace(part[:idx]))
			host = strings.TrimSpace(part[idx+1:])
		}
		if host == "" {
			continue
		}
		if !strings.Contains(host, "://") {
			proxyScheme := "http"
			if strings.HasPrefix(scheme, "socks") {
				proxyScheme = "socks5"
			}
			host = proxyScheme + "://" + host
		}
		u, err := url.Parse(host)
		if err != nil || u.Host == "" {
			continue
		}
		if scheme == "" {
			scheme = "all"
		}
		servers[scheme] = u
	}
	return servers
}

func (c *systemProxyConfig) proxyFor(scheme string) *url.URL {
	if c == nil {
		return nil
	}
	scheme = strings.ToLower(scheme)
	if u := c.servers[scheme]; u != nil {
		return u
	}
	if u := c.servers["all"]; u != nil {
		return u
	}
	if u := c.servers["http"]; u != nil {
		return u
	}
	if u := c.servers["https"]; u != nil {
		return u
	}
	return c.servers["socks"]
}

func shouldBypassProxy(host, port string, rules []string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return true
	}
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.IsLoopback() {
		return true
	}
	for _, raw := range rules {
		rule := strings.ToLower(strings.TrimSpace(raw))
		if rule == "" {
			continue
		}
		if rule == "*" {
			return true
		}
		if rule == "<local>" {
			if !strings.Contains(host, ".") {
				return true
			}
			continue
		}
		ruleHost, rulePort := splitProxyRule(rule)
		if rulePort != "" && rulePort != port {
			continue
		}
		ruleHost = strings.Trim(ruleHost, "[]")
		if strings.Contains(ruleHost, "/") {
			if _, network, err := net.ParseCIDR(ruleHost); err == nil {
				if ip := net.ParseIP(host); ip != nil && network.Contains(ip) {
					return true
				}
			}
			continue
		}
		if strings.HasPrefix(ruleHost, "*.") {
			base := ruleHost[2:]
			if host == base || strings.HasSuffix(host, "."+base) {
				return true
			}
			continue
		}
		if strings.HasSuffix(ruleHost, ".*") {
			if strings.HasPrefix(host, strings.TrimSuffix(ruleHost, "*")) {
				return true
			}
			continue
		}
		if strings.Contains(ruleHost, "*") {
			if ok, _ := path.Match(ruleHost, host); ok {
				return true
			}
			continue
		}
		base := strings.TrimPrefix(ruleHost, ".")
		if host == base || strings.HasSuffix(host, "."+base) {
			return true
		}
	}
	return false
}

func splitProxyRule(rule string) (host, port string) {
	if h, p, err := net.SplitHostPort(rule); err == nil {
		return h, p
	}
	if idx := strings.LastIndex(rule, ":"); idx > 0 && strings.Count(rule, ":") == 1 {
		if _, err := strconv.Atoi(rule[idx+1:]); err == nil {
			return rule[:idx], rule[idx+1:]
		}
	}
	return rule, ""
}
