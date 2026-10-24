// scan.go 远程采集脚本与输出解析（RHEL 系）。
//
// 数据来源是发行版自带的 updateinfo 元数据（dnf/yum updateinfo list --security）——
// 这正是 RHEL 系「官方修复方案」的机器可读形态：公告编号（RHSA/CVE）+ 严重级 +
// 受影响包 + 修复版本。解析保持宽容：yum(3)/dnf(4) 的输出列序与大小写并不完全一致。
package linuxpatch

import (
	"regexp"
	"strings"
)

// scanScript 远程采集脚本：===分段=== 输出（部署执行器会把 stdout/stderr 合流）。
// 全程只读（list / summary / check-update / rpm -q / apt list / 文件探测），不安装、不修改任何东西。
//
// 支持两族发行版，按包管理器分支：
//   - RHEL 系（dnf/yum）：updateinfo 元数据是官方修复方案的机器可读形态（公告号/严重级/修复版本）；
//   - Debian/Ubuntu 系（apt）：本地没有公告元数据（USN/DSA 在外网库里），口径取
//     `apt list --upgradable` 中目标仓库带 `-security` 的包（Ubuntu jammy-security /
//     Debian bookworm-security）——包粒度、严重级未知、无 CVE 编号，这是**本地可判定**的边界；
//     待重启判定用标准标记文件 /var/run/reboot-required。
//
// 兼容性说明：
//   - LC_ALL=C 强制英文输出（严重级/元数据关键词的解析都按英文匹配，中文 locale 会认不出）；
//   - dnf 与 yum 的 updateinfo 子命令参数不同（--security vs security），按退出码回退；
//   - CVE 引用映射走 updateinfo info 的 References/CVEs 字段（ADVREF 段，宿主机侧 awk 只留
//     「公告号|引用」两列，避免把描述正文搬回来）。**不能用 list --with-cve**：dnf 官方语义是
//     「用 CVE 编号替代公告编号打印」——公告号列会被整个换掉，按公告粒度修复全废（线上踩过，
//     计划表里出现 dnf upgrade --advisory=CVE-… 这种跑不通的命令）；
//   - UPDATEMETA 段用于识别「仓库没同步安全公告数据」——这是内网镜像最常见的坑：
//     updateinfo 会以成功退出 + 空输出返回，不探测的话会把「无法判定」误报成「已是最新」；
//   - CHECKUPDATE 段用 check-update 的退出码（100=有更新 / 0=无）区分「真的没更新」与
//     「有更新但安全公告数据缺失」；apt 分支按有无 upgradable 行回 yes/no；
//   - REBOOT 段探测「是否需要重启才生效」：RHEL 用 needs-restarting -r（只读检测命令，不执行重启，
//     不违「远程不得执行重启」铁律）退化为运行内核比对；apt 用 /var/run/reboot-required 标记文件；
//   - rpm -q 的 "package not installed" 走 stderr 合流，由解析层按行过滤。
const scanScript = `export LC_ALL=C
echo '===OS==='; if [ -r /etc/os-release ]; then . /etc/os-release 2>/dev/null; echo "${ID:-unknown}|${VERSION_ID:-}|${ID_LIKE:-}|${PRETTY_NAME:-}"; else echo "unknown|||"; fi
PM=""; command -v dnf >/dev/null 2>&1 && PM=dnf; [ -z "$PM" ] && command -v yum >/dev/null 2>&1 && PM=yum; [ -z "$PM" ] && command -v apt-get >/dev/null 2>&1 && PM=apt-get
echo '===PM==='
echo "${PM:-none}"
if [ -z "$PM" ]; then echo '===ERR===未找到 dnf/yum/apt-get（不受支持的发行版）'; exit 0; fi
if [ "$PM" = "apt-get" ]; then
  echo '===UPDATEMETA==='
  apt-get --version 2>/dev/null | head -n 1
  echo '===UPDATES==='
  APTOUT=$(apt list --upgradable 2>/dev/null | grep -v '^Listing')
  printf '%s\n' "$APTOUT"
  echo '===ADVREF==='
  echo '===REBOOT==='
  if [ -f /var/run/reboot-required ]; then echo yes; else echo no; fi
  echo '===CHECKUPDATE==='
  printf '%s\n' "$APTOUT" | grep -q 'upgradable from:' && echo yes || echo no
  echo '===DONE==='
  exit 0
fi
echo '===UPDATEMETA==='
$PM -q updateinfo summary 2>&1 | head -n 2
echo '===UPDATES==='
UOUT=$($PM -q updateinfo list --security 2>/dev/null); RC=$?
if [ $RC -ne 0 ]; then UOUT=$($PM -q updateinfo list security 2>/dev/null); RC=$?; fi
if [ $RC -ne 0 ]; then echo '__NO_UPDATEINFO__'; else printf '%s\n' "$UOUT"; fi
echo '===ADVREF==='
INFO=$($PM -q updateinfo info --security 2>/dev/null)
[ -z "$INFO" ] && INFO=$($PM -q updateinfo info security 2>/dev/null)
[ -z "$INFO" ] && INFO=$($PM -q updateinfo info 2>/dev/null)
printf '%s\n' "$INFO" | awk '
/^[[:space:]]*(Name|Update ID)[[:space:]]*:/ { v=$0; sub(/^[[:space:]]*(Name|Update ID)[[:space:]]*:[[:space:]]*/, "", v); name=v; inref=0; next }
/^[[:space:]]*(References|CVEs)[[:space:]]*:/ { inref=1; v=$0; sub(/^[[:space:]]*(References|CVEs)[[:space:]]*:[[:space:]]*/, "", v); if (v!="") print name "|" v; next }
/^[[:space:]]*Description[[:space:]]*:/ { inref=0; next }
/^=+/ { inref=0; next }
/^[A-Za-z][A-Za-z ]*[[:space:]]*:/ { inref=0; next }
inref && /^[[:space:]]+[^[:space:]]/ { line=$0; gsub(/^[[:space:]]+/, "", line); print name "|" line }
'
echo '===REBOOT==='
if command -v needs-restarting >/dev/null 2>&1; then
  needs-restarting -r >/dev/null 2>&1
  [ $? -eq 1 ] && echo yes || echo no
else
  RUNNING=$(uname -r)
  LATEST=$(rpm -q kernel --qf '%{VERSION}-%{RELEASE}.%{ARCH}\n' 2>/dev/null | sort -V | tail -n 1)
  if [ -n "$LATEST" ] && [ "$RUNNING" != "$LATEST" ]; then echo yes; else echo no; fi
fi
echo '===CHECKUPDATE==='
$PM -q check-update >/dev/null 2>&1
CU=$?
if [ $CU -eq 100 ]; then echo yes; elif [ $CU -eq 0 ]; then echo no; else echo unknown; fi
echo '===DONE==='`

// rpmQueryScript 第二轮：按包名批量查已安装版本（一行 NAME|VERSION-RELEASE）。
// 没装的包会在 stderr 上报错，解析层只认含 '|' 的行。
func rpmQueryScript(pkgs []string) string {
	return "rpm -q --qf '%{NAME}|%{VERSION}-%{RELEASE}\\n' " + strings.Join(pkgs, " ")
}

// OsInfo /etc/os-release 的关键字段。
type OsInfo struct {
	ID        string `json:"id"`
	VersionID string `json:"version_id"`
	IDLike    string `json:"id_like"`
	Pretty    string `json:"pretty"`
}

// Advisory 一条待修复的安全更新。RHEL 系 = updateinfo 的一行（公告号粒度）；
// apt 系 = `apt list --upgradable` 里来自 -security 仓库的一行（**包粒度**，
// ID/Kind 用包名与 "APT" 承载，严重级本地不可得给 Unknown，CVE 无来源为空）。
type Advisory struct {
	ID        string   `json:"id"`       // RHSA-2024:4251 / CVE-2024-2961 / apt 场景为包名
	Kind      string   `json:"kind"`     // RHSA / RHBA / RHEA / CVE / APT
	Severity  string   `json:"severity"` // Critical / Important / Moderate / Low / Unknown
	Package   string   `json:"package"`  // 受影响包名
	Fixed     string   `json:"fixed"`    // 修复版本 version-release（epoch 已去掉）
	Arch      string   `json:"arch"`
	CVEs      []string `json:"cves,omitempty"`      // 公告引用的 CVE 编号（--with-cve 列；老版 dnf/yum 为空）
	Installed string   `json:"installed,omitempty"` // apt 场景：upgradable from 里的当前版本（RHEL 系走 rpm -q）
}

// ScanParsed 一次采集的解析结果。
type ScanParsed struct {
	OS             OsInfo
	PM             string
	Advisories     []Advisory
	AdvRefs        map[string][]string // 公告号 → CVE 引用（===ADVREF=== 段，updateinfo info 的 References）
	RebootRequired bool                // ===REBOOT===：有已安装更新需重启才生效（内核等）
	NoMeta         bool                // updateinfo 命令失败（__NO_UPDATEINFO__）
	MetaMissing    bool                // 仓库没提供公告数据（"No advisory information available"）
	Pending        string              // check-update 语义：yes（有更新）/ no / unknown
	Samples        []string            // 公告段前 3 行原文（归一后，展示用）
	RawSamples     []string            // 同上但为归一前的原始字节（hex 证据用）
	UpdatesLines   int                 // 公告段总行数
	ScriptErr      string              // 脚本层面的错误说明（===ERR===）
}

// ansiRe ANSI 转义序列（颜色/光标码）：某些环境（dnf.conf color=always、强制 CLICOLOR）
// 会给输出染色，色码粘在公告编号上会让整行认不出来 —— 解析前统一剥掉。
var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// homoglyphReplacer 把常见「肉眼同形」的 Unicode 变体归一到 ASCII：全角字母/数字/
// 冒号/连字符、各种破折号（– — ‑ − ‐）。线上踩过：输出看着就是
// "RHSA-2026:18597 Low/Sec. ..."，实际字节过不了任何 ASCII 判断 —— 一条公告都解析不出来，
// 而这类字符都是可打印的，转义展示根本看不出差异。
var homoglyphReplacer = strings.NewReplacer(
	"－", "-", "–", "-", "—", "-", "‑", "-", "−", "-", "‐", "-",
	"：", ":",
	"Ｒ", "R", "ｒ", "r", "Ｈ", "H", "ｈ", "h", "Ｓ", "S", "ｓ", "s", "Ａ", "A", "ａ", "a",
	"Ｃ", "C", "ｃ", "c", "Ｖ", "V", "ｖ", "v", "Ｅ", "E", "ｅ", "e", "Ｌ", "L", "ｌ", "l", "Ｍ", "M", "ｍ", "m",
	"Ｂ", "B", "ｂ", "b", "Ｎ", "N", "ｎ", "n", "Ｗ", "W", "ｗ", "w",
	"０", "0", "１", "1", "２", "2", "３", "3", "４", "4",
	"５", "5", "６", "6", "７", "7", "８", "8", "９", "9",
)

// normalizeSource 归一输出：剥色码 → 同形字符转 ASCII。所有解析入口都先过这里。
func normalizeSource(s string) string { return homoglyphReplacer.Replace(stripANSI(s)) }

// supportedIDs 支持的发行版 ID：RHEL 系 + Debian/Ubuntu 系（主流两家）。
var supportedIDs = map[string]bool{
	"rhel": true, "centos": true, "rocky": true, "almalinux": true, "ol": true, "oracle": true,
	"debian": true, "ubuntu": true,
}

// Supported 判断是否落在支持范围：发行版 ID 明确命中，或 ID_LIKE 里带血缘关键词
// （rhel/centos/fedora 系；debian/ubuntu 系——覆盖 Mint/Pop!_OS/Kali 等衍生版）。
func Supported(os OsInfo) bool {
	if supportedIDs[strings.ToLower(os.ID)] {
		return true
	}
	like := strings.ToLower(os.IDLike)
	for _, kw := range []string{"rhel", "centos", "debian", "ubuntu"} {
		if strings.Contains(like, kw) {
			return true
		}
	}
	return false
}

// ParseScanOutput 解析采集脚本输出。逐行做归一（剥色码 + 同形字符转 ASCII），
// 同时保留公告段的原始字节样本（排查用）。
func ParseScanOutput(out string) ScanParsed {
	var p ScanParsed
	section := ""
	for _, raw := range strings.Split(out, "\n") {
		rawLine := strings.TrimRight(raw, "\r")
		if rawLine == "" {
			continue
		}
		line := normalizeSource(rawLine)
		switch line {
		case "===OS===", "===PM===", "===UPDATEMETA===", "===UPDATES===", "===ADVREF===", "===REBOOT===", "===CHECKUPDATE===", "===DONE===":
			section = line
			continue
		}
		if strings.HasPrefix(line, "===ERR===") {
			p.ScriptErr = strings.TrimPrefix(line, "===ERR===")
			continue
		}
		if line == "__NO_UPDATEINFO__" {
			p.NoMeta = true
			continue
		}
		switch section {
		case "===OS===":
			parts := strings.SplitN(line, "|", 4)
			p.OS = OsInfo{ID: parts[0]}
			if len(parts) > 1 {
				p.OS.VersionID = parts[1]
			}
			if len(parts) > 2 {
				p.OS.IDLike = parts[2]
			}
			if len(parts) > 3 {
				p.OS.Pretty = parts[3]
			}
		case "===PM===":
			if line != "none" {
				p.PM = line
			}
		case "===UPDATEMETA===":
			if strings.Contains(strings.ToLower(line), "no advisory information available") {
				p.MetaMissing = true
			}
		case "===UPDATES===":
			p.UpdatesLines++
			if len(p.Samples) < 3 {
				p.Samples = append(p.Samples, line)
				p.RawSamples = append(p.RawSamples, rawLine)
			}
			if p.PM == "apt-get" {
				if adv, ok := parseAptLine(line); ok {
					p.Advisories = append(p.Advisories, adv)
				}
			} else if adv, ok := parseAdvisoryLine(line); ok {
				p.Advisories = append(p.Advisories, adv)
			}
		case "===ADVREF===":
			// 宿主机侧 awk 产出「公告号|引用原文」两列；引用可能是 CVE 编号、逗号列表
			// 或 redhat 的 CVE URL，统一用正则抽 CVE 编号。
			if i := strings.Index(line, "|"); i > 0 {
				id := strings.TrimSpace(line[:i])
				cves := extractCVEs(line[i+1:])
				if id != "" && len(cves) > 0 {
					if p.AdvRefs == nil {
						p.AdvRefs = map[string][]string{}
					}
					p.AdvRefs[id] = mergeIDs(p.AdvRefs[id], cves)
				}
			}
		case "===REBOOT===":
			if strings.EqualFold(strings.TrimSpace(line), "yes") {
				p.RebootRequired = true
			}
		case "===CHECKUPDATE===":
			p.Pending = line
		}
	}
	// CVE 引用按公告号回填（列表行本身不带 CVE，映射来自 ADVREF 段）
	for i := range p.Advisories {
		if cves := p.AdvRefs[p.Advisories[i].ID]; len(cves) > 0 {
			p.Advisories[i].CVEs = mergeIDs(p.Advisories[i].CVEs, cves)
		}
	}
	return p
}

// mergeIDs 合并两组编号（去重、保持原顺序）。
func mergeIDs(dst, add []string) []string {
	seen := map[string]bool{}
	for _, s := range dst {
		seen[s] = true
	}
	for _, s := range add {
		if !seen[s] {
			seen[s] = true
			dst = append(dst, s)
		}
	}
	return dst
}

// advisoryKeywords 公告编号关键词（大小写不敏感，允许粘连前缀/后缀）。
// RHEL 系各家的安全公告前缀并不相同，都要认：
//
//	RHSA/RHBA/RHEA 红帽；RLSA/RLBA/RLEA Rocky；ALSA/ALBA/ALEA Alma；
//	ELSA/ELBA/ELEA Oracle；CESA/CEBA/CEEA CentOS；CVE 为通用漏洞编号。
//
// 线上踩过：Rocky 的公告是 RLSA-，只认 RHSA 导致 926 行一条都没解析出来。
var advisoryKeywords = []string{
	"RHSA-", "RHBA-", "RHEA-",
	"RLSA-", "RLBA-", "RLEA-",
	"ALSA-", "ALBA-", "ALEA-",
	"ELSA-", "ELBA-", "ELEA-",
	"CESA-", "CEBA-", "CEEA-",
	"CVE-",
}

// cveRe CVE 编号形态（大小写不敏感）。--with-cve 的列在各 dnf 版本间格式不一
// （单独一列 / 逗号分隔 / 列位置不同），解析按整行正则抓，不依赖列序。
var cveRe = regexp.MustCompile(`(?i)CVE-\d{4}-\d{4,}`)

// extractCVEs 从整行抓所有 CVE 编号（去重、统一大写，保持出现顺序）。
func extractCVEs(line string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range cveRe.FindAllString(line, -1) {
		u := strings.ToUpper(m)
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

// parseAdvisoryLine 解析一行 updateinfo 输出（宽容版，绝不当守门员）。
//
// 判定只看一条：行内任意字段**含公告编号关键词**（RHSA-/RHBA-/RHEA-/CVE-）即收下；
// 编号从关键词处截断、原样透传，不做形状校验 —— 线上实测踩过「肉眼完全正常的行」
// 因不可见字节差异（全角冒号之类）过不了正则，直接导致一条公告都没解析出来。
// NEVRA 拆不动也保留半成品行（包名原样、修复版本留空）；不含关键词的行才拒绝。
func parseAdvisoryLine(line string) (Advisory, bool) {
	line = normalizeSource(line) // 直调入口同样先归一（ParseScanOutput 已归一，这里兜底）
	fields := strings.Fields(line)
	idx, cut := -1, -1
	for i, f := range fields {
		u := strings.ToUpper(f)
		hit := -1
		for _, kw := range advisoryKeywords {
			if j := strings.Index(u, kw); j >= 0 && (hit < 0 || j < hit) {
				hit = j
			}
		}
		if hit >= 0 {
			idx, cut = i, hit
			break
		}
	}
	if idx < 0 || idx == len(fields)-1 { // 没有关键词，或关键词后没有 NEVRA 字段
		return Advisory{}, false
	}
	id := fields[idx][cut:] // 截掉可能粘连的前缀（颜色码/杂字残渣）
	sev := severityOf(strings.ToLower(strings.Join(fields[idx+1:len(fields)-1], " ")))
	nevra := fields[len(fields)-1]
	cves := extractCVEs(line)
	name, ver, arch, ok := parseNEVRA(nevra)
	if !ok {
		return Advisory{ID: id, Kind: kindOf(id), Severity: sev, Package: nevra, CVEs: cves}, true
	}
	return Advisory{
		ID:       id,
		Kind:     kindOf(id),
		Severity: sev,
		Package:  name,
		Fixed:    ver,
		Arch:     arch,
		CVEs:     cves,
	}, true
}

// parseAptLine 解析一行 `apt list --upgradable` 输出（Debian/Ubuntu 系）：
//
//	pkg/archives target_version arch [upgradable from: current_version]
//
// 只有目标仓库带 -security（Ubuntu 的 jammy-security / Debian 的 bookworm-security）才算安全更新；
// -updates/-backports 等普通更新不产生计划行。行不通就拒绝（Warning/表头等杂讯交给 Samples 留档）。
func parseAptLine(line string) (Advisory, bool) {
	if !strings.Contains(line, "[upgradable from:") {
		return Advisory{}, false
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return Advisory{}, false
	}
	slash := strings.Index(fields[0], "/")
	if slash <= 0 {
		return Advisory{}, false
	}
	pkg, archives := fields[0][:slash], fields[0][slash+1:]
	secure := false
	for _, a := range strings.Split(archives, ",") {
		if strings.Contains(a, "-security") {
			secure = true
			break
		}
	}
	if !secure {
		return Advisory{}, false
	}
	cur := ""
	if i := strings.Index(line, "upgradable from:"); i >= 0 {
		cur = strings.TrimSuffix(strings.TrimSpace(line[i+len("upgradable from:"):]), "]")
		cur = strings.TrimSpace(cur)
	}
	return Advisory{
		ID: pkg, Kind: "APT", Severity: "Unknown",
		Package: pkg, Fixed: fields[1], Installed: cur,
	}, true
}

// kindOf 取公告类型前缀（RHSA / RHBA / RHEA / CVE）。
func kindOf(id string) string { return strings.SplitN(id, "-", 2)[0] }

// severityOf 从中间列里认严重级：dnf 是 "Important/Sec."，yum 可能把类型放在前面。
// 认不出就给 Unknown，不猜。
func severityOf(mid string) string {
	for _, s := range []string{"critical", "important", "moderate", "low"} {
		if strings.Contains(mid, s) {
			switch s {
			case "critical":
				return "Critical"
			case "important":
				return "Important"
			case "moderate":
				return "Moderate"
			case "low":
				return "Low"
			}
		}
	}
	return "Unknown"
}

// nevraRe NVRA 拆分：包名允许带 '-'（如 kernel-core），版本段 V-R 各不含 '-'，
// 末尾 .arch。贪婪的 (.+) 会从右往左留出恰好两段，epoch（0:）含在版本段里稍后剥掉。
var nevraRe = regexp.MustCompile(`^(.+)-([^-]+-[^-]+)\.([^.]+)$`)

// parseNEVRA 拆分 NEVRA（可能带 epoch，也可能不带）。
func parseNEVRA(nevra string) (name, ver, arch string, ok bool) {
	m := nevraRe.FindStringSubmatch(nevra)
	if m == nil {
		return "", "", "", false
	}
	ver = m[2]
	// 剥 epoch："0:4.2.46-62.el7_9" -> "4.2.46-62.el7_9"（展示层统一不带 epoch；
	// epoch 非 0 时保留信息没有意义——升级按公告执行，不靠这个版本号做比较）
	if i := strings.Index(ver, ":"); i >= 0 {
		ver = ver[i+1:]
	}
	return m[1], ver, m[3], true
}

// ParseRpmQ 解析 rpm -q 输出为「包名 → 已安装版本」；只认 NAME|V-R 行（stderr 杂讯自动滤掉）。
func ParseRpmQ(out string) map[string]string {
	installed := map[string]string{}
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		i := strings.Index(line, "|")
		if i <= 0 {
			continue
		}
		name := strings.TrimSpace(line[:i])
		ver := strings.TrimSpace(line[i+1:])
		if name == "" || ver == "" || strings.Contains(name, " ") {
			continue
		}
		installed[name] = ver
	}
	return installed
}

// restartHint 升级后建议重启的包（内核与基础库，RHEL 系 + Debian/Ubuntu 包名口径；
// updateinfo 的 reboot_suggested 标记没法从 list 子命令低成本拿到，这里用包名启发式，
// 宁多提示不遗漏——apt 侧另有 /var/run/reboot-required 做主机级兜底）。
func restartHint(pkg string) bool {
	for _, p := range []string{"kernel", "linux-image", "linux-modules", "linux-generic"} {
		if strings.HasPrefix(pkg, p) {
			return true
		}
	}
	switch pkg {
	case "glibc", "glibc-common", "systemd", "systemd-libs", "openssl", "openssl-libs", "dbus", "dbus-libs",
		"libc6", "libc-bin", "libssl3", "libssl3t64", "libssl1.1", "libpam0g", "linux-base":
		return true
	}
	return false
}

// fixImpact 升级该包对运行中业务的**附带影响**（空 = 无特殊影响）。
// 包管理器升级这些包时会重启对应服务、或让运行中进程继续用旧版本——这些影响必须在
// 执行前看得见（用户口径：「例如我更新 docker 会导致 docker 重启，这些问题需要标注一下」）。
// 启发式、宁多提示不遗漏，与 restartHint（需重启）互补：这里管「服务重启/中断」，那里管「主机重启」。
func fixImpact(pkg string) string {
	for _, c := range []struct{ prefix, text string }{
		{"docker", "会重启 Docker 守护进程，运行中的容器可能短暂中断"},
		{"containerd", "会重启 containerd，容器可能短暂中断"},
		{"podman", "会重启 Podman 相关服务，容器可能短暂中断"},
		{"nginx", "会重启 Nginx，站点短暂不可用"},
		{"httpd", "会重启 Apache，站点短暂不可用"},
		{"apache2", "会重启 Apache，站点短暂不可用"},
		{"haproxy", "会重启 HAProxy，负载均衡短暂中断"},
		{"keepalived", "会重启 Keepalived，VIP 可能短暂漂移"},
		{"mysql", "会重启 MySQL，数据库连接中断"},
		{"mariadb", "会重启 MariaDB，数据库连接中断"},
		{"postgresql", "会重启 PostgreSQL，数据库连接中断"},
		{"redis", "会重启 Redis，缓存/会话连接短暂中断"},
		{"mongodb", "会重启 MongoDB，数据库连接中断"},
		{"rabbitmq", "会重启 RabbitMQ，消息队列短暂中断"},
		{"kafka", "会重启 Kafka，消息队列短暂中断"},
		{"elasticsearch", "会重启 Elasticsearch，节点短暂离线（有副本时通常无感）"},
		{"etcd", "会重启 etcd，集群元数据服务短暂中断"},
		{"kubelet", "影响 Kubernetes 节点组件（kubelet）"},
		{"kubeadm", "影响 Kubernetes 节点组件（kubeadm）"},
		{"openssh", "会重启 SSH 服务（既有连接保留，新登录可能瞬断）"},
	} {
		if strings.HasPrefix(pkg, c.prefix) {
			return c.text
		}
	}
	if strings.HasPrefix(pkg, "java") || strings.HasPrefix(pkg, "openjdk") {
		return "已运行的 Java 服务需重启进程才能用上新版本"
	}
	return ""
}

// SeverityRank 排序权重（越严重越大）；未知排最后。
func SeverityRank(sev string) int {
	switch sev {
	case "Critical":
		return 4
	case "Important":
		return 3
	case "Moderate":
		return 2
	case "Low":
		return 1
	}
	return 0
}
