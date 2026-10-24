//go:build windows

package containerscan

import "syscall"

// hiddenWindow 子进程隐藏控制台窗口。
// 桌面版是 windowsgui 构建（没有控制台），不设 HideWindow 时每次调 trivy 会闪一个黑框。
func hiddenWindow() *syscall.SysProcAttr {
	const createNoWindow = 0x08000000
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
