// install.go 引擎自动安装：从 GitHub Releases 下载 trivy 到 data/bin，校验 sha256 后落盘。
//
// 为什么下载到 data/bin 而不是「内封装进 exe」：
//   - 编进主程序要 +70MB（每个平台各嵌一份，跨平台发行包还要分别构建），
//     而 trivy 是**可替换的外部依赖**（季度更新、CVE 库也照样要联网更新），
//     内嵌会让「升级 trivy」变成「重新发版」；
//   - data/bin 是应用自己的数据目录，卸载重装只要保留数据目录就还在，
//     备份/迁移时跟数据库一起带走，语义上等价于「装在自己家里」；
//   - 仍然保留手动路径：设置项 trivy_path / INFRA_OPS_TRIVY / PATH 优先于这里。
//
// 下载源顺序与 rabbitmq 资产代下同族（代理优先、GitHub 直连垫底）——实测直连
// 会先白等一个建连超时。哈希校验走同一 release 的 checksums.txt，**取不到校验文件
// 就拒绝安装**：把一个未校验的可执行文件落盘并调用，风险和收益不成比例。
package containerscan

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"infra-ops/model"
)

// trivyVersion 固定的发行版本：跟着它更新即可，不在运行时查 latest
// （多一次 API 请求、多一个失败点，且 latest 变化会让「同一次扫描」的行为不可复现）。
const trivyVersion = "0.76.0"

const installTimeout = 5 * time.Minute

// installHTTP 代下客户端：建连与响应头各自限时（与 stack_asset 的代下同口径）。
var installHTTP = &http.Client{
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	},
}

// trivyURLs 按「代理优先、直连垫底」给出候选下载地址。
func trivyURLs(name string) []string {
	raw := "https://github.com/aquasecurity/trivy/releases/download/v" + trivyVersion + "/" + name
	return []string{
		"https://gh-proxy.com/" + raw,
		"https://gh.ddlc.top/" + raw,
		"https://ghfast.top/" + raw,
		raw,
	}
}

// trivyAsset 当前平台对应的发布包名，以及是否为 zip。
func trivyAsset() (name string, isZip bool, err error) {
	arch := runtime.GOARCH
	prefix := "trivy_" + trivyVersion + "_"
	switch runtime.GOOS {
	case "windows":
		if arch != "amd64" {
			return "", false, fmt.Errorf("Windows/%s 没有官方 trivy 发行包，请手动指定可执行文件", arch)
		}
		return prefix + "windows-64bit.zip", true, nil
	case "linux":
		switch arch {
		case "amd64":
			return prefix + "Linux-64bit.tar.gz", false, nil
		case "arm64":
			return prefix + "Linux-ARM64.tar.gz", false, nil
		}
	case "darwin":
		switch arch {
		case "amd64":
			return prefix + "macOS-64bit.tar.gz", false, nil
		case "arm64":
			return prefix + "macOS-ARM64.tar.gz", false, nil
		}
	}
	return "", false, fmt.Errorf("%s/%s 没有官方 trivy 发行包，请手动指定可执行文件", runtime.GOOS, arch)
}

// ---------------- 进度状态 ----------------

// installJob 单例安装任务（同一时刻只允许一个）。
type installJob struct {
	mu      sync.Mutex
	running bool
	phase   string
	message string
	started time.Time
	done    atomic.Int64
	total   atomic.Int64
}

func (j *installJob) begin() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.running {
		return false
	}
	j.running = true
	j.phase = "downloading"
	j.message = "准备下载…"
	j.started = time.Now()
	j.done.Store(0)
	j.total.Store(0)
	return true
}

func (j *installJob) set(phase, msg string) {
	j.mu.Lock()
	j.phase, j.message = phase, msg
	j.mu.Unlock()
}

func (j *installJob) end() {
	j.mu.Lock()
	j.running = false
	j.mu.Unlock()
}

func (j *installJob) snapshot() model.ContainerEngineInstall {
	j.mu.Lock()
	defer j.mu.Unlock()
	return model.ContainerEngineInstall{
		Running: j.running, Phase: j.phase, Message: j.message,
		Done: j.done.Load(), Total: j.total.Load(),
	}
}

// ---------------- 安装流程 ----------------

// BeginInstall 发起安装（已在安装则直接返回当前进度）。
func (h *Handler) BeginInstall() model.ContainerEngineInstall {
	if !h.install.begin() {
		return h.install.snapshot()
	}
	go h.runInstall()
	return h.install.snapshot()
}

// InstallState 当前安装进度。
func (h *Handler) InstallState() model.ContainerEngineInstall {
	return h.install.snapshot()
}

func (h *Handler) runInstall() {
	defer h.install.end()

	asset, isZip, err := trivyAsset()
	if err != nil {
		h.install.set("error", err.Error())
		return
	}
	dir := filepath.Join("data", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.install.set("error", "创建 data/bin 失败："+err.Error())
		return
	}

	h.install.set("verifying", "获取 sha256 校验文件…")
	want, err := fetchChecksum(asset)
	if err != nil {
		h.install.set("error", "获取校验文件失败（未校验的二进制不允许安装）："+err.Error())
		return
	}

	h.install.set("downloading", "正在下载 "+asset)
	tmp := filepath.Join(dir, fmt.Sprintf(".trivy-dl-%d", time.Now().UnixNano()))
	got, err := downloadOne(trivyURLs(asset), tmp, &h.install)
	if err != nil {
		os.Remove(tmp)
		h.install.set("error", "下载失败："+err.Error())
		return
	}
	if !strings.EqualFold(got, want) {
		os.Remove(tmp)
		h.install.set("error", fmt.Sprintf("sha256 校验失败：期望 %s，实际 %s", want, got))
		return
	}

	h.install.set("extracting", "校验通过，正在解压…")
	exe := filepath.Join(dir, "trivy")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if err := extractBinary(tmp, isZip, exe); err != nil {
		os.Remove(tmp)
		h.install.set("error", "解压失败："+err.Error())
		return
	}
	os.Remove(tmp)
	h.install.set("done", fmt.Sprintf("已安装 trivy %s 到 %s", trivyVersion, exe))
}

// fetchChecksum 取 release 的 checksums.txt，返回目标资产的 sha256。
func fetchChecksum(asset string) (string, error) {
	name := "trivy_" + trivyVersion + "_checksums.txt"
	var lastErr error
	for _, u := range trivyURLs(name) {
		body, err := httpGet(u, 1<<20)
		if err != nil {
			lastErr = err
			continue
		}
		if sum := parseChecksum(body, asset); sum != "" {
			return sum, nil
		}
		return "", fmt.Errorf("校验文件里没有 %s", asset)
	}
	return "", lastErr
}

// parseChecksum 从 checksums.txt 里取目标资产的 sha256。
// 行格式：`<sha256>  <文件名>`；二进制模式下文件名前可能带 `*`。
func parseChecksum(body, asset string) string {
	for _, line := range strings.Split(body, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == asset {
			return f[0]
		}
	}
	return ""
}

func httpGet(url string, limit int64) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := installHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s 返回 %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return string(b), err
}

// progressReader 统计已下载字节（前端据此显示进度条）。
type progressReader struct {
	r   io.Reader
	job *installJob
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.job.done.Add(int64(n))
	}
	return n, err
}

// downloadOne 按候选地址顺序下载，返回实际内容的 sha256。
// 只有真正读到内容才算成功；中途失败会换下一个源（代理偶发 502/超时）。
func downloadOne(urls []string, dst string, job *installJob) (string, error) {
	var lastErr error
	for _, u := range urls {
		sum, err := downloadTo(u, dst, job)
		if err == nil {
			return sum, nil
		}
		lastErr = err
		job.done.Store(0)
		job.set("downloading", "当前源失败，换下一个地址重试…")
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用的下载地址")
	}
	return "", lastErr
}

func downloadTo(url, dst string, job *installJob) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), installTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := installHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s 返回 %d", url, resp.StatusCode)
	}
	job.total.Store(resp.ContentLength)

	f, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	hasher := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, hasher), &progressReader{r: resp.Body, job: job})
	closeErr := f.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// ---------------- 解压 ----------------

func extractBinary(archive string, isZip bool, dst string) error {
	if isZip {
		return unzipBinary(archive, dst)
	}
	return untarBinary(archive, dst)
}

// isTrivyName 只认 trivy / trivy.exe 这个文件名。
// 不用完整路径匹配是为了兼容不同版本打包层级，也顺便挡住 zip slip（只落固定目标文件）。
func isTrivyName(p string) bool {
	base := strings.ToLower(filepath.Base(p))
	return base == "trivy" || base == "trivy.exe"
}

func unzipBinary(archive, dst string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !isTrivyName(f.Name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeExecutable(rc, dst)
		rc.Close()
		return err
	}
	return fmt.Errorf("压缩包里没有 trivy 可执行文件")
}

func untarBinary(archive, dst string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg || !isTrivyName(hdr.Name) {
			continue
		}
		return writeExecutable(tr, dst)
	}
	return fmt.Errorf("压缩包里没有 trivy 可执行文件")
}

// writeExecutable 先写临时文件再原子替换：直接覆盖正在被调用的 trivy 会失败（Windows 文件锁）。
func writeExecutable(r io.Reader, dst string) error {
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	_ = os.Chmod(tmp, 0o755)
	_ = os.Remove(dst)
	return os.Rename(tmp, dst)
}
