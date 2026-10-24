package containerscan

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestTrivyAsset 资产名必须与 GitHub Release 的真实命名一致（拼错就是 404）。
func TestTrivyAsset(t *testing.T) {
	name, isZip, err := trivyAsset()
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		if err != nil || name != "trivy_"+trivyVersion+"_windows-64bit.zip" || !isZip {
			t.Fatalf("windows 资产 = %q isZip=%v err=%v", name, isZip, err)
		}
		return
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		if err != nil || name != "trivy_"+trivyVersion+"_Linux-64bit.tar.gz" || isZip {
			t.Fatalf("linux 资产 = %q isZip=%v err=%v", name, isZip, err)
		}
		return
	}
	// 其它平台只断言不 panic，且名字里带版本号
	if err == nil && !strings.Contains(name, trivyVersion) {
		t.Fatalf("资产名没带版本号：%q", name)
	}
}

// TestParseChecksum 两种行格式都要认（普通与二进制模式的 * 前缀）。
func TestParseChecksum(t *testing.T) {
	const body = `d1e8f0  trivy_0.76.0_checksums.txt
abc123def456  trivy_0.76.0_windows-64bit.zip
789aaa  *trivy_0.76.0_Linux-64bit.tar.gz
`
	if got := parseChecksum(body, "trivy_0.76.0_windows-64bit.zip"); got != "abc123def456" {
		t.Fatalf("普通行解析 = %q", got)
	}
	if got := parseChecksum(body, "trivy_0.76.0_Linux-64bit.tar.gz"); got != "789aaa" {
		t.Fatalf("* 前缀行解析 = %q", got)
	}
	if got := parseChecksum(body, "trivy_0.76.0_macOS-ARM64.tar.gz"); got != "" {
		t.Fatalf("不存在的资产应返回空，实际 %q", got)
	}
}

// TestIsTrivyName 只认文件名本身：压缩包内带路径层级（trivy_0.76.0_windows-64bit/trivy.exe）要能取到，
// 但 xxx/trivy 这种同名不同目录的也必须命中（我们只落固定目标，不存在路径穿越）。
func TestIsTrivyName(t *testing.T) {
	yes := []string{"trivy", "trivy.exe", "trivy_0.76.0_windows-64bit/trivy.exe", "./trivy"}
	no := []string{"trivy.yaml", "trivy.db", "trivy.exe.sig", "README.md", ""}
	for _, p := range yes {
		if !isTrivyName(p) {
			t.Fatalf("%q 应被识别为可执行文件", p)
		}
	}
	for _, p := range no {
		if isTrivyName(p) {
			t.Fatalf("%q 不应被识别为可执行文件", p)
		}
	}
}

// TestExtractZip 从 zip 里取出 trivy.exe 并落盘（含子目录层级）。
func TestExtractZip(t *testing.T) {
	dir := t.TempDir()
	arc := filepath.Join(dir, "a.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("trivy_0.76.0_windows-64bit/trivy.exe")
	w.Write([]byte("binary-content"))
	other, _ := zw.Create("trivy_0.76.0_windows-64bit/README.md")
	other.Write([]byte("readme"))
	zw.Close()
	if err := os.WriteFile(arc, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(dir, "trivy.exe")
	if err := extractBinary(arc, true, dst); err != nil {
		t.Fatalf("解压失败：%v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("读落盘文件失败：%v", err)
	}
	if string(got) != "binary-content" {
		t.Fatalf("内容 = %q", got)
	}
}

// TestExtractTarGz Linux/macOS 的发行包是 tar.gz。
func TestExtractTarGz(t *testing.T) {
	dir := t.TempDir()
	arc := filepath.Join(dir, "a.tar.gz")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("binary-content")
	tw.WriteHeader(&tar.Header{Name: "trivy", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write(body)
	tw.Close()
	gz.Close()
	if err := os.WriteFile(arc, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(dir, "trivy")
	if err := extractBinary(arc, false, dst); err != nil {
		t.Fatalf("解压失败：%v", err)
	}
	got, _ := os.ReadFile(dst)
	if string(got) != "binary-content" {
		t.Fatalf("内容 = %q", got)
	}
}

// TestExtractMissing 压缩包里没有 trivy 时必须报错（不能静默留下空文件）。
func TestExtractMissing(t *testing.T) {
	dir := t.TempDir()
	arc := filepath.Join(dir, "a.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("trivy.db")
	w.Write([]byte("x"))
	zw.Close()
	os.WriteFile(arc, buf.Bytes(), 0o644)

	if err := extractBinary(arc, true, filepath.Join(dir, "trivy.exe")); err == nil {
		t.Fatal("应当报「压缩包里没有 trivy」")
	}
}

// TestLocateTrivyFallsBack 设置项路径失效时必须继续探测 data/bin，而不是直接判不可用。
func TestLocateTrivyFallsBack(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "data", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "trivy"
	if runtime.GOOS == "windows" {
		name = "trivy.exe"
	}
	target := filepath.Join(bin, name)
	if err := os.WriteFile(target, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 切工作目录到临时目录：locateTrivy 用 cwd/data/bin 探测
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	h := &Handler{}
	got, err := h.locateTrivy()
	if err != nil {
		t.Fatalf("应命中 data/bin，实际报错：%v", err)
	}
	if !strings.HasSuffix(filepath.ToSlash(got), "data/bin/"+name) {
		t.Fatalf("命中路径 = %q", got)
	}
}
