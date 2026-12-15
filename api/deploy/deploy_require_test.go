package deploy

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"infra-ops/model"
)

// 依赖检查失败时必须分清「命令跑了但失败」和「命令根本没跑成」：
// 后者套用依赖 hint 会把排查方向带到「没装 Docker」，而真实原因可能是凭据/网络。
func TestRequireFailMessage(t *testing.T) {
	dep := model.TemplateDependency{Check: "command -v docker >/dev/null 2>&1", Hint: "此模板基于 Docker，请先安装 Docker"}

	if got := requireFailMessage(dep, &ssh.ExitError{}, ""); got != dep.Hint {
		t.Fatalf("退出码非 0 应给模板 hint，实际 %q", got)
	}

	connErr := errors.New("ssh: handshake failed: ssh: unable to authenticate")
	got := requireFailMessage(dep, connErr, "")
	if strings.Contains(got, dep.Hint) {
		t.Fatalf("连接失败不能套用依赖 hint：%q", got)
	}
	if !strings.Contains(got, "执行失败") || !strings.Contains(got, "unable to authenticate") {
		t.Fatalf("连接失败应带真实原因：%q", got)
	}

	// 模板没写 hint 时用检查命令的首行输出，比只回显命令本身有用
	got = requireFailMessage(model.TemplateDependency{Check: "docker info"},
		&ssh.ExitError{}, "\nCannot connect to the Docker daemon\nmore detail\n")
	if !strings.Contains(got, "Cannot connect to the Docker daemon") || strings.Contains(got, "more detail") {
		t.Fatalf("应取首行非空输出：%q", got)
	}

	got = requireFailMessage(model.TemplateDependency{Check: "docker info"}, &ssh.ExitError{}, "")
	if !strings.Contains(got, "docker info") {
		t.Fatalf("无输出时应回显检查命令：%q", got)
	}
}

func TestHostIPOfFallback(t *testing.T) {
	if got := hostIPOf(nil, 33); got != "#33" {
		t.Fatalf("主机信息缺失时应回落 ID，实际 %q", got)
	}
	if got := hostIPOf(&model.Host{IP: "10.0.0.1"}, 33); got != "10.0.0.1" {
		t.Fatalf("有 IP 时应优先用 IP，实际 %q", got)
	}
}
