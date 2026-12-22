//go:build !windows

package aiopenai

func loadWindowsProxyConfig() *systemProxyConfig { return nil }
