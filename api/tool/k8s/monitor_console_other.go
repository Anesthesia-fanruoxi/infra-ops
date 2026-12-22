//go:build !windows

package k8s

import "os/exec"

func hideMonitorConsole(*exec.Cmd) {}
