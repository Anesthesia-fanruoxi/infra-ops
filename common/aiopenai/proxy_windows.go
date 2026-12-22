//go:build windows

package aiopenai

import "golang.org/x/sys/windows/registry"

const internetSettingsKey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

func loadWindowsProxyConfig() *systemProxyConfig {
	key, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKey, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer key.Close()
	enable, _, err := key.GetIntegerValue("ProxyEnable")
	if err != nil || enable == 0 {
		return nil
	}
	server, _, err := key.GetStringValue("ProxyServer")
	if err != nil || server == "" {
		return nil
	}
	servers := parseWindowsProxyServer(server)
	if len(servers) == 0 {
		return nil
	}
	override, _, _ := key.GetStringValue("ProxyOverride")
	return &systemProxyConfig{servers: servers, bypass: splitProxyRules(override)}
}
