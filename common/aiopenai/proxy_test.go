package aiopenai

import "testing"

func TestParseWindowsProxyServer(t *testing.T) {
	cfg := &systemProxyConfig{servers: parseWindowsProxyServer("127.0.0.1:7897")}
	if got := cfg.proxyFor("https"); got == nil || got.String() != "http://127.0.0.1:7897" {
		t.Fatalf("single proxy parse got %v", got)
	}
	if got := cfg.proxyFor("http"); got == nil || got.String() != "http://127.0.0.1:7897" {
		t.Fatalf("single proxy http got %v", got)
	}
	cfg = &systemProxyConfig{servers: parseWindowsProxyServer("http=127.0.0.1:8080;https=127.0.0.1:8443;socks=127.0.0.1:1080")}
	if got := cfg.proxyFor("http"); got == nil || got.String() != "http://127.0.0.1:8080" {
		t.Fatalf("http proxy got %v", got)
	}
	if got := cfg.proxyFor("https"); got == nil || got.String() != "http://127.0.0.1:8443" {
		t.Fatalf("https proxy got %v", got)
	}
	if got := cfg.proxyFor("socks"); got == nil || got.String() != "socks5://127.0.0.1:1080" {
		t.Fatalf("socks proxy got %v", got)
	}
	if len(parseWindowsProxyServer(" ; ")) != 0 {
		t.Fatal("empty proxy config should be ignored")
	}
}

func TestShouldBypassProxy(t *testing.T) {
	rules := splitProxyRules("localhost;127.*;192.168.*;10.*;172.16.*;<local>;*.dlaxh.com;internal.corp;10.0.0.0/8;example.com:8080")
	cases := []struct {
		host, port string
		want       bool
	}{
		{"localhost", "443", true},
		{"127.0.0.1", "443", true},
		{"127.8.9.10", "", true},
		{"192.168.1.20", "", true},
		{"10.1.2.3", "", true},
		{"172.16.5.4", "", true},
		{"intranet", "", true},
		{"api.dlaxh.com", "", true},
		{"dlaxh.com", "", true},
		{"foo.internal.corp", "", true},
		{"10.20.30.40", "", true},
		{"example.com", "8080", true},
		{"example.com", "443", false},
		{"apihub.agnes-ai.com", "443", false},
		{"api.example.com", "", false},
	}
	for _, c := range cases {
		if got := shouldBypassProxy(c.host, c.port, rules); got != c.want {
			t.Fatalf("shouldBypassProxy(%q,%q)=%v，期望 %v", c.host, c.port, got, c.want)
		}
	}
	if !shouldBypassProxy("::1", "443", nil) {
		t.Fatal("IPv6 loopback should bypass proxy")
	}
	if !shouldBypassProxy("api.example.com", "", []string{"*"}) {
		t.Fatal("wildcard rule should bypass all")
	}
}
