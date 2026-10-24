//go:build !windows

package containerscan

import "syscall"

// hiddenWindow 非 Windows 平台无需隐藏窗口（Linux/macOS 构建里没有这个概念）。
func hiddenWindow() *syscall.SysProcAttr { return nil }
