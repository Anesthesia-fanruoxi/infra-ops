// trivy.go 扫描引擎（P1：外挂 trivy 二进制，结果按 OSV 口径落库）。
//
// 为什么先外挂 trivy 而不是自研：CVE 覆盖与误报处理是这类工具真正的成本所在，
// trivy-db 已经把 Debian/Ubuntu/Alpine/RHEL 系的公告与版本区间都整理好了。
// 平台先用它把「取像 → 扫描 → 落表 → 页面 → 与部署链路联动」跑通，
// 等口径稳定后，取像与解包换自研（归属层信息就是那时才有的），漏洞匹配走 OSV。
//
// 可执行文件查找顺序：设置项 trivy_path > 环境变量 INFRA_OPS_TRIVY >
// 数据目录 data/bin/trivy(.exe) > PATH。缓存固定在 data/trivy-cache，
// 与数据库同目录，备份/迁移时一起带走。
package containerscan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"infra-ops/model"
)

const (
	trivyCacheDir = "data/trivy-cache"
	// 外网拉 trivy-db 首次要下 ~130MB，给足预算；超时由 ctx 兜底
	trivyTimeout = 20 * time.Minute
	// 单次扫描落库的漏洞上限：畸形镜像可能报几万条，再多页面也没法看
	maxVulnsPerScan = 5000
)

// 漏洞库源优先级：ECR Public 优先，ghcr 兜底。
//
// 为什么要显式指定而不能用 trivy 的默认顺序（mirror.gcr.io → ghcr.io）：
//   - 实测 2026-10-20 本机：mirror.gcr.io 直连超时；ghcr.io 可达但只有 ~25KB/s，
//     130MB 要一个多小时，远超 trivy 默认 5 分钟超时；
//   - trivy 在**首个源连接超时**时不会自动换下一个源，直接把 FATAL 抛出来
//     （用户看到的就是 "OCI repository error ... dial tcp ... "）。
//
// public.ecr.aws 上是同一制品（manifest digest 与 ghcr 完全一致），
// 实测 4.19MB/s，129MB 用 52 秒拉完。
const (
	trivyDBRepoECR  = "public.ecr.aws/aquasecurity/trivy-db:2"
	trivyDBRepoGHCR = "ghcr.io/aquasecurity/trivy-db:2"
	trivyJavaDBECR  = "public.ecr.aws/aquasecurity/trivy-java-db:1"
	trivyJavaDBGHCR = "ghcr.io/aquasecurity/trivy-java-db:1"
	// 本地库超过这个年龄才尝试联网更新：内网/弱网环境下每次扫描都去拉库会白等 5 分钟超时
	dbFreshWindow = 24 * time.Hour
)

// trivyDBRepos 漏洞库源列表，可用 INFRA_OPS_TRIVY_DB_REPO 覆盖（逗号分隔多个）。
func trivyDBRepos() []string {
	if v := strings.TrimSpace(os.Getenv("INFRA_OPS_TRIVY_DB_REPO")); v != "" {
		var out []string
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{trivyDBRepoECR, trivyDBRepoGHCR}
}

// trivyJavaDBRepos Java 索引库源（镜像里有 jar 时才会用到），覆盖方式同上。
func trivyJavaDBRepos() []string {
	if v := strings.TrimSpace(os.Getenv("INFRA_OPS_TRIVY_JAVA_DB_REPO")); v != "" {
		var out []string
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{trivyJavaDBECR, trivyJavaDBGHCR}
}

// localDBPath 本地漏洞库文件路径。
func localDBPath() string { return filepath.Join(trivyCacheDir, "db", "trivy.db") }

// localDBFresh 本地库存在且不超过 dbFreshWindow。
func localDBFresh() bool {
	fi, err := os.Stat(localDBPath())
	return err == nil && time.Since(fi.ModTime()) < dbFreshWindow
}

func localDBExists() bool {
	_, err := os.Stat(localDBPath())
	return err == nil
}

// trivyReport trivy `--format json` 的节选（只取落库需要的字段）。
type trivyReport struct {
	SchemaVersion int    `json:"SchemaVersion"`
	ArtifactName  string `json:"ArtifactName"`
	Metadata      struct {
		OS struct {
			Family string `json:"Family"`
			Name   string `json:"Name"`
		} `json:"OS"`
		RepoDigests []string `json:"RepoDigests"`
		ImageID     string   `json:"ImageID"`
	} `json:"Metadata"`
	Results []trivyResult `json:"Results"`
}

// trivyResult 一个扫描目标（镜像里的某个包集合 / 源码里的某个 manifest）。
//
// Type 是依赖生态（golang / npm / pom / pip…），Class 是 os-pkgs 与 lang-pkgs 的分界：
// 我们只收 lang-pkgs —— OS 包漏洞与服务实际暴露面几乎无关（见 convertReport 注释）。
type trivyResult struct {
	Target          string         `json:"Target"`
	Class           string         `json:"Class"`
	Type            string         `json:"Type"`
	Packages        []trivyPackage `json:"Packages"`
	Vulnerabilities []trivyVuln    `json:"Vulnerabilities"`
}

// trivyPackage --list-all-pkgs 时给出的依赖清单，只用来统计「这个服务有多少依赖」。
// Relationship 为 root 的是项目自身（go.mod 的主模块），不计入依赖数。
type trivyPackage struct {
	Name         string `json:"Name"`
	Version      string `json:"Version"`
	Relationship string `json:"Relationship"`
}

type trivyVuln struct {
	VulnerabilityID  string `json:"VulnerabilityID"`
	PkgName          string `json:"PkgName"`
	PkgPath          string `json:"PkgPath"`
	InstalledVersion string `json:"InstalledVersion"`
	FixedVersion     string `json:"FixedVersion"`
	Severity         string `json:"Severity"`
	Title            string `json:"Title"`
	PrimaryURL       string `json:"PrimaryURL"`
	// VendorIDs 是厂商库的编号（Go 是 GO-2026-xxxx，与 CVE 互为别名）。
	// 工程师通常按 GO-xxxx 搜，落进 aliases 才能被搜到。
	VendorIDs []string `json:"VendorIDs"`
	// Description 上游公告原文（英文，几百字）：AI 逐条解释成因靠它，不是靠猜标题。
	Description string `json:"Description"`
	// Relationship：direct / indirect（源码扫描时 trivy 会算依赖树；镜像扫描通常为空）。
	// indirect 的漏洞只能等上游发版，对「我该改哪个依赖」没有指导意义，前端要能区分。
	Relationship string `json:"Relationship"`
	CVSS         map[string]struct {
		V3Score float64 `json:"V3Score"`
		V2Score float64 `json:"V2Score"`
	} `json:"CVSS"`
}

// trivyVersionInfo `trivy version --format json` 的节选。
type trivyVersionInfo struct {
	Version         string `json:"Version"`
	VulnerabilityDB struct {
		Version    int       `json:"Version"`
		NextUpdate time.Time `json:"NextUpdate"`
		UpdatedAt  time.Time `json:"UpdatedAt"`
	} `json:"VulnerabilityDB"`
}

// locateTrivy 找到可用的 trivy 可执行文件。
// 设置项里配的路径失效时**继续往下探测**（用户可能改了目录/删了旧文件），
// 全找不到才把「设置项已失效」写进错误，避免一句笼统的「未检测到」让人无从下手。
func (h *Handler) locateTrivy() (string, error) {
	stale := ""
	if h.d.Settings != nil {
		if p, err := h.d.Settings.Get("trivy_path"); err == nil {
			if p = strings.TrimSpace(p); p != "" {
				if fileExists(p) {
					return p, nil
				}
				stale = p
			}
		}
	}
	if p := strings.TrimSpace(os.Getenv("INFRA_OPS_TRIVY")); p != "" && fileExists(p) {
		return p, nil
	}
	name := "trivy"
	if runtime.GOOS == "windows" {
		name = "trivy.exe"
	}
	if wd, err := os.Getwd(); err == nil {
		p := filepath.Join(wd, "data", "bin", name)
		if fileExists(p) {
			return p, nil
		}
	}
	if p, err := exec.LookPath("trivy"); err == nil {
		return p, nil
	}
	if stale != "" {
		return "", fmt.Errorf("设置里的 trivy 路径已失效（%s），data/bin 与 PATH 中也没有找到", stale)
	}
	return "", fmt.Errorf("未检测到 trivy（已检查设置项、INFRA_OPS_TRIVY、data/bin 与 PATH）")
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// EngineStatus 读取引擎状态（版本 + 漏洞库更新时间）。未就绪时把原因带回前端。
func (h *Handler) EngineStatus() model.ContainerEngineStatus {
	bin, err := h.locateTrivy()
	if err != nil {
		return model.ContainerEngineStatus{Ready: false, Error: err.Error()}
	}
	st := model.ContainerEngineStatus{Path: bin}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "version", "--format", "json")
	cmd.SysProcAttr = hiddenWindow()
	out, err := cmd.Output()
	if err == nil {
		var info trivyVersionInfo
		if json.Unmarshal(out, &info) == nil {
			st.Version = info.Version
			if !info.VulnerabilityDB.UpdatedAt.IsZero() {
				st.DBUpdatedAt = info.VulnerabilityDB.UpdatedAt.Local().Format("2006-01-02 15:04")
			}
		}
	}
	if st.Version == "" {
		// 老版本不支持 version --format json，退回文本输出取首行
		cmd2 := exec.CommandContext(ctx, bin, "--version")
		cmd2.SysProcAttr = hiddenWindow()
		if out2, err2 := cmd2.Output(); err2 == nil {
			line := strings.TrimSpace(strings.SplitN(string(out2), "\n", 2)[0])
			st.Version = line
		}
	}
	if st.Version == "" {
		return model.ContainerEngineStatus{Ready: false, Path: bin, Error: "trivy 无法执行，请检查文件是否完整"}
	}
	// 0.76 的 `version --format json` 只回 {"Version":"…"}，不再带 VulnerabilityDB；
	// 库的更新时间改看缓存文件的 mtime（trivy 每次更新库都会重写 trivy.db）。
	if st.DBUpdatedAt == "" {
		if fi, err := os.Stat(filepath.Join(trivyCacheDir, "db", "trivy.db")); err == nil {
			st.DBUpdatedAt = fi.ModTime().Format("2006-01-02 15:04")
		}
	}
	st.Ready = true
	return st
}

// scanOptions 一次 trivy 调用的参数。
type scanOptions struct {
	Image    string // host/repo:tag（不带 scheme）
	Platform string
	Insecure bool
	Username string
	Password string
	// SkipDBUpdate 本地库新鲜时直接用它：弱网环境下每次扫描都去联网更新=白等一个超时
	SkipDBUpdate bool
}

// runTrivy 执行扫描并解析报告。错误信息带上 stderr 尾部——trivy 的失败原因
// （认证失败 / TLS / 拉不到 db）全在 stderr，不回传的话用户只看到 exit status。
func (h *Handler) runTrivy(bin string, opt scanOptions) (*trivyReport, error) {
	ctx, cancel := context.WithTimeout(context.Background(), trivyTimeout)
	defer cancel()

	args := []string{
		"image",
		"--image-src", "remote",
		"--format", "json",
		"--quiet",
		"--scanners", "vuln",
		// 只收第三方依赖（language packages）。OS 包（glibc / openssl / bash…）的漏洞
		// 只有在服务真的对外暴露对应协议时才可利用，混进结果只会把「该升级的那个库」埋掉。
		"--pkg-types", "library",
		"--no-progress",
		"--timeout", "15m",
		"--cache-dir", trivyCacheDir,
	}
	// 显式给出库源，不走 trivy 内置的 mirror.gcr.io 优先顺序（见上方常量注释）
	for _, repo := range trivyDBRepos() {
		args = append(args, "--db-repository", repo)
	}
	for _, repo := range trivyJavaDBRepos() {
		args = append(args, "--java-db-repository", repo)
	}
	if opt.SkipDBUpdate {
		args = append(args, "--skip-db-update")
	}
	if opt.Platform != "" {
		args = append(args, "--platform", opt.Platform)
	}
	if opt.Insecure {
		args = append(args, "--insecure")
	}
	args = append(args, opt.Image)

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = hiddenWindow()
	cmd.Env = os.Environ()
	// 凭据走环境变量：命令行参数会出现在进程列表里（本机桌面应用，仍不值得暴露）
	if opt.Username != "" {
		cmd.Env = append(cmd.Env, "TRIVY_USERNAME="+opt.Username, "TRIVY_PASSWORD="+opt.Password)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("扫描超时（%d 分钟）：镜像过大或漏洞库下载过慢", int(trivyTimeout.Minutes()))
		}
		return nil, fmt.Errorf("%s", friendlyTrivyError(stderr.String(), err))
	}

	var rep trivyReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		return nil, fmt.Errorf("解析扫描结果失败（输出 %d 字节）：%v", stdout.Len(), err)
	}
	return &rep, nil
}

// friendlyTrivyError 把 trivy 的原始报错翻译成「哪一步失败 + 下一步做什么」。
//
// 原文里的 `OCI repository error: dial tcp … connectex` / `context deadline exceeded`
// 对使用者没有信息量 —— 他需要知道的是「这是漏洞库下载失败，不是镜像有问题」。
// 原文截断后附在末尾，方便排查时不丢线索。
func friendlyTrivyError(stderr string, runErr error) string {
	raw := strings.TrimSpace(stderr)
	if raw == "" {
		return "扫描失败：" + runErr.Error()
	}
	low := strings.ToLower(raw)
	const hint = "库源默认 public.ecr.aws/aquasecurity/trivy-db:2，可用 INFRA_OPS_TRIVY_DB_REPO 覆盖"
	switch {
	case strings.Contains(low, "trivy-db") || strings.Contains(low, "vulnerability db"):
		if strings.Contains(low, "deadline exceeded") {
			return "漏洞库下载超时：网络到库源太慢，" + hint + "。原始信息：" + truncRunes(raw, 300)
		}
		return "漏洞库下载失败：网络无法访问库源，" + hint + "。原始信息：" + truncRunes(raw, 300)
	case strings.Contains(low, "unauthorized") || strings.Contains(low, "authentication required"):
		return "镜像仓库认证失败：请检查该仓库连接的用户名与密码。原始信息：" + truncRunes(raw, 300)
	case strings.Contains(low, "tls") || strings.Contains(low, "x509"):
		return "镜像仓库 TLS 校验失败：自建仓库可勾选「不校验证书（insecure）」。原始信息：" + truncRunes(raw, 300)
	}
	return "扫描失败：" + truncRunes(raw, 600)
}

// reportSummary trivy 报告里真正要落库的部分。
type reportSummary struct {
	Digest     string
	OSFamily   string
	OSVersion  string
	Vulns      []model.ContainerVuln
	Ecosystems []string // 去重后的生态（go / npm / maven…），按发现顺序
	PkgCount   int      // 解析到的依赖总数（唯一 name@version）
}

// convertReport 把 trivy 报告转成落库结构（OSV 口径）。
//
// 只收 lang-pkgs：扫描参数已经加了 --pkg-types library，正常不会有 OS 包；
// 这里再按 Class 兜一次，避免老版本 trivy 忽略该参数时把 OS 包混进来。
func convertReport(rep *trivyReport) reportSummary {
	out := reportSummary{
		OSFamily:  strings.ToLower(rep.Metadata.OS.Family),
		OSVersion: rep.Metadata.OS.Name,
	}
	for _, d := range rep.Metadata.RepoDigests {
		if i := strings.LastIndex(d, "@"); i >= 0 {
			out.Digest = d[i+1:]
			break
		}
	}
	if out.Digest == "" {
		out.Digest = rep.Metadata.ImageID
	}

	seen := map[string]bool{}
	pkgs := map[string]bool{}
	ecoSeen := map[string]bool{}

outer:
	for _, res := range rep.Results {
		if res.Class != "" && res.Class != "lang-pkgs" {
			continue
		}
		eco := ecosystemOf(res.Type)
		if eco != "" && !ecoSeen[eco] {
			ecoSeen[eco] = true
			out.Ecosystems = append(out.Ecosystems, eco)
		}
		for _, p := range res.Packages {
			// root 是项目自身（go.mod 的主模块），算进「依赖数」会让数字虚高 1
			if p.Name == "" || p.Relationship == "root" {
				continue
			}
			pkgs[p.Name+"@"+p.Version] = true
		}
		for _, v := range res.Vulnerabilities {
			// 同一 CVE 可能在多个 Target 下重复出现（如 openssl 与 libssl），
			// 但包名 + 版本不同就是不同的事实，按三元组去重
			key := v.VulnerabilityID + "|" + v.PkgName + "|" + v.InstalledVersion
			if seen[key] {
				continue
			}
			seen[key] = true
			out.Vulns = append(out.Vulns, model.ContainerVuln{
				VulnID:       v.VulnerabilityID,
				Aliases:      v.VendorIDs,
				PkgName:      v.PkgName,
				PkgPath:      v.PkgPath,
				Installed:    v.InstalledVersion,
				Fixed:        v.FixedVersion,
				Severity:     normalizeSeverity(v.Severity),
				CVSS:         maxCVSS(v.CVSS),
				Title:        truncRunes(v.Title, 300),
				Description:  truncRunes(v.Description, 400),
				URL:          v.PrimaryURL,
				Target:       res.Target,
				Class:        res.Class,
				Ecosystem:    eco,
				Relationship: strings.ToLower(strings.TrimSpace(v.Relationship)),
			})
			if len(out.Vulns) >= maxVulnsPerScan {
				break outer
			}
		}
	}
	out.PkgCount = len(pkgs)
	return out
}

// ecosystemOf 把 trivy 的 Target Type 归一到「语言生态」，用于按生态聚合与展示。
// 不认识的原样返回（小写），至少不会丢信息。
func ecosystemOf(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "golang", "go", "gobinary", "gomod":
		return "golang"
	case "npm", "yarn", "pnpm", "bun":
		return "npm"
	case "pom", "gradle", "maven", "jar", "sbt":
		return "maven"
	case "pip", "pipenv", "poetry", "uv", "conda-pkg", "python-pkg":
		return "pypi"
	case "gem", "bundler":
		return "ruby"
	case "cargo", "cargo-lock":
		return "rust"
	case "composer":
		return "php"
	case "nuget", "dotnet-core", "packages-lock":
		return "nuget"
	case "pub":
		return "dart"
	case "cocoapods", "swift":
		return "swift"
	case "conan":
		return "c/c++"
	}
	return strings.ToLower(strings.TrimSpace(t))
}

// normalizeSeverity 统一成大写五档，未知一律 UNKNOWN（前端按它配色）。
func normalizeSeverity(s string) string {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "CRITICAL", "HIGH", "MEDIUM", "LOW":
		return strings.ToUpper(strings.TrimSpace(s))
	default:
		return "UNKNOWN"
	}
}

// maxCVSS 取各来源里的最高分（NVD / RedHat 可能都给，分数不同）。
func maxCVSS(m map[string]struct {
	V3Score float64 `json:"V3Score"`
	V2Score float64 `json:"V2Score"`
}) float64 {
	var best float64
	for _, v := range m {
		if v.V3Score > best {
			best = v.V3Score
		}
		if v.V2Score > best {
			best = v.V2Score
		}
	}
	return best
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// shortDigest 展示用短摘要（sha256:abcd…）。
func shortDigest(d string) string {
	if len(d) <= 19 {
		return d
	}
	return d[:19] + "…"
}

// formatDuration 毫秒转「12.3s」/「2m18s」。
func formatDuration(ms int64) string {
	if ms < 1000 {
		return strconv.FormatInt(ms, 10) + "ms"
	}
	sec := float64(ms) / 1000
	if sec < 60 {
		return strconv.FormatFloat(sec, 'f', 1, 64) + "s"
	}
	return fmt.Sprintf("%dm%02ds", int(sec)/60, int(sec)%60)
}
