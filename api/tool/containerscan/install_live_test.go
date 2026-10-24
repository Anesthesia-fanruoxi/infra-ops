package containerscan

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestZZLiveInstall 真实下载一次（默认跳过，仅在 LIVE_INSTALL=1 时跑）。
// 目的是验证：代理顺序 → sha256 校验 → 解压 → 落盘 → locateTrivy 能找到，整条链路真的通。
func TestZZLiveInstall(t *testing.T) {
	if os.Getenv("LIVE_INSTALL") == "" {
		t.Skip("仅 LIVE_INSTALL=1 时执行")
	}
	dir := t.TempDir()
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	h := &Handler{}
	h.BeginInstall()
	deadline := time.Now().Add(8 * time.Minute)
	last := ""
	for time.Now().Before(deadline) {
		st := h.InstallState()
		if st.Phase+st.Message != last {
			t.Logf("[%s] %s (%d/%d)", st.Phase, st.Message, st.Done, st.Total)
			last = st.Phase + st.Message
		}
		if !st.Running {
			break
		}
		time.Sleep(800 * time.Millisecond)
	}
	st := h.InstallState()
	if st.Phase != "done" {
		t.Fatalf("安装未完成：%s / %s", st.Phase, st.Message)
	}

	bin, err := h.locateTrivy()
	if err != nil {
		t.Fatalf("安装后仍找不到 trivy：%v", err)
	}
	fi, err := os.Stat(bin)
	if err != nil {
		t.Fatalf("落盘文件不存在：%v", err)
	}
	t.Logf("安装成功：%s（%d 字节）", bin, fi.Size())
	if filepath.Base(bin) != "trivy"+exeSuffix() {
		t.Fatalf("文件名异常：%s", bin)
	}
}

func exeSuffix() string {
	if os.PathSeparator == '\\' {
		return ".exe"
	}
	return ""
}
