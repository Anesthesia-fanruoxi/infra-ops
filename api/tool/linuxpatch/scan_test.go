package linuxpatch

import (
	"strings"
	"testing"
)

// dnfOut（RHEL 8/9 风格）：--security、公告行 "ID Important/Sec. NEVRA"
const dnfOut = `===OS===
rhel|8.9||Red Hat Enterprise Linux 8.9 (Ootpa)
===PM===
dnf
===UPDATES===
RHSA-2024:4251 Important/Sec. glibc-2.28-164.el8.x86_64
RHSA-2024:4252 Moderate/Sec. kernel-core-4.18.0-513.11.1.el8_9.x86_64
CVE-2024-2961 Important/Sec. glibc-2.28-164.el8.x86_64
RHSA-2023:0001 Low/Sec. bash-0:4.2.46-62.el7_9.x86_64
===DONE===`

// yumOut（CentOS 7 风格）：security 子命令、严重级列序不同、大小写更乱
const yumOut = `===OS===
centos|7||CentOS Linux 7 (Core)
===PM===
yum
===UPDATES===
RHSA-2014:1306 security/Sec. bash-4.2.46-62.el7_9.x86_64
RHSA-2016:0001 critical/Sec. openssl-libs-1.0.2k-25.el7_9.x86_64
===DONE===`

func TestParseScanOutputDNF(t *testing.T) {
	p := ParseScanOutput(dnfOut)
	if p.OS.ID != "rhel" || p.OS.VersionID != "8.9" || !Supported(p.OS) {
		t.Fatalf("OS 解析不对: %+v", p.OS)
	}
	if p.PM != "dnf" || len(p.Advisories) != 4 {
		t.Fatalf("PM/公告数不对: %q %d", p.PM, len(p.Advisories))
	}
	a0 := p.Advisories[0]
	if a0.ID != "RHSA-2024:4251" || a0.Kind != "RHSA" || a0.Severity != "Important" ||
		a0.Package != "glibc" || a0.Fixed != "2.28-164.el8" || a0.Arch != "x86_64" {
		t.Fatalf("首条公告解析不对: %+v", a0)
	}
	// kernel-core：包名带 '-'，NEVRA 拆分要准
	if p.Advisories[1].Package != "kernel-core" || p.Advisories[1].Fixed != "4.18.0-513.11.1.el8_9" {
		t.Fatalf("kernel-core NEVRA 解析不对: %+v", p.Advisories[1])
	}
	// CVE 行 kinds 与 epoch 剥离（0: 前缀应去掉）
	if p.Advisories[2].Kind != "CVE" {
		t.Fatalf("CVE 行 kind 不对: %+v", p.Advisories[2])
	}
	if p.Advisories[3].Fixed != "4.2.46-62.el7_9" {
		t.Fatalf("epoch 未剥离: %+v", p.Advisories[3])
	}
}

func TestParseScanOutputYumStyle(t *testing.T) {
	p := ParseScanOutput(yumOut)
	if p.PM != "yum" || len(p.Advisories) != 2 {
		t.Fatalf("yum 输出解析不对: %q %d", p.PM, len(p.Advisories))
	}
	if p.Advisories[0].Severity != "Unknown" {
		// "security/Sec." 里没有严重级词，认不出就 Unknown，不猜
		t.Fatalf("认不出严重级时应为 Unknown: %+v", p.Advisories[0])
	}
	if p.Advisories[1].Severity != "Critical" || p.Advisories[1].Package != "openssl-libs" {
		t.Fatalf("critical 行解析不对: %+v", p.Advisories[1])
	}
}

func TestParseScanOutputNoMetaAndUnsupported(t *testing.T) {
	noMeta := ParseScanOutput("===OS===\nrhel|9.2||RHEL 9.2\n===PM===\ndnf\n===UPDATES===\n__NO_UPDATEINFO__\n===DONE===")
	if !noMeta.NoMeta || len(noMeta.Advisories) != 0 {
		t.Fatalf("元数据不可用应单独标记: %+v", noMeta)
	}
	// Debian/Ubuntu 现在在支持范围内（2026-10-16 扩展）
	for _, os := range []OsInfo{{ID: "debian"}, {ID: "ubuntu"}, {ID: "linuxmint", IDLike: "ubuntu debian"}} {
		if !Supported(os) {
			t.Fatalf("%+v 应在支持范围（Debian/Ubuntu 系）", os)
		}
	}
	// 真正不支持的发行版（无 dnf/yum/apt-get）
	other := ParseScanOutput("===OS===\nalpine|3.19||Alpine Linux\n===PM===none\n===ERR===未找到 dnf/yum/apt-get（不受支持的发行版）\n")
	if Supported(other.OS) || other.ScriptErr == "" {
		t.Fatalf("Alpine 应判不支持: %+v", other)
	}
	// 衍生版血缘：ID_LIKE 带 rhel/centos 也接受
	like := OsInfo{ID: "anolis", IDLike: "rhel centos fedora"}
	if !Supported(like) {
		t.Fatal("ID_LIKE 含 rhel 应视为支持")
	}
}

func TestParseRpmQ(t *testing.T) {
	out := "glibc|2.28-164.el8\n" +
		"package kernel-core is not installed\n" + // stderr 合流杂讯
		"kernel-core|4.18.0-477.10.1.el8_8\n"
	got := ParseRpmQ(out)
	if got["glibc"] != "2.28-164.el8" || got["kernel-core"] != "4.18.0-477.10.1.el8_8" {
		t.Fatalf("rpm -q 解析不对: %v", got)
	}
	if _, has := got["package kernel-core is not installed"]; has {
		t.Fatal("stderr 杂讯不应进结果")
	}
}

func TestRestartHintAndSort(t *testing.T) {
	for _, pkg := range []string{"kernel", "kernel-core", "glibc", "openssl-libs", "systemd"} {
		if !restartHint(pkg) {
			t.Fatalf("%s 应提示重启", pkg)
		}
	}
	if restartHint("curl") || restartHint("bash") {
		t.Fatal("普通包不该提示重启")
	}
	rows := []planRow{
		{HostID: 2, ID: "RHSA-2", Severity: "Low"},
		{HostID: 1, ID: "RHSA-1", Severity: "Moderate"},
		{HostID: 1, ID: "RHSA-0", Severity: "Critical"},
	}
	sortPlan(rows)
	if rows[0].ID != "RHSA-0" || rows[1].ID != "RHSA-1" || rows[2].ID != "RHSA-2" {
		t.Fatalf("排序应为 主机→严重级降序: %+v", rows)
	}
}

// TestFixImpact 修复影响标注（用户口径「例如更新 docker 会导致 docker 重启，需要标注一下」）：
// 服务型包给出「会重启 X」的影响文案；普通包为空；与 restartHint（主机重启）互补。
func TestFixImpact(t *testing.T) {
	cases := []struct{ pkg, want string }{
		{"docker-ce", "会重启 Docker 守护进程，运行中的容器可能短暂中断"},
		{"docker.io", "会重启 Docker 守护进程，运行中的容器可能短暂中断"},
		{"nginx", "会重启 Nginx，站点短暂不可用"},
		{"mysql-server-8.0", "会重启 MySQL，数据库连接中断"},
		{"postgresql-14", "会重启 PostgreSQL，数据库连接中断"},
		{"redis-server", "会重启 Redis，缓存/会话连接短暂中断"},
		{"rabbitmq-server", "会重启 RabbitMQ，消息队列短暂中断"},
		{"kubelet", "影响 Kubernetes 节点组件（kubelet）"},
	}
	for _, c := range cases {
		if got := fixImpact(c.pkg); got != c.want {
			t.Fatalf("fixImpact(%q) = %q，期望 %q", c.pkg, got, c.want)
		}
	}
	if fixImpact("curl") != "" || fixImpact("vim") != "" {
		t.Fatal("普通包不应报修复影响")
	}
}

func TestScanScriptMarkers(t *testing.T) {
	// 脚本自身不变量：分段标记齐全、只读命令（不出现 install / upgrade / update -y 之类写操作）
	for _, marker := range []string{"===OS===", "===PM===", "===UPDATES===", "===ADVREF===", "===REBOOT===", "===DONE===", "updateinfo"} {
		if !strings.Contains(scanScript, marker) {
			t.Fatalf("采集脚本缺少 %s", marker)
		}
	}
	// 公告列表仍是普通 list（回退链：--security → security 方言）
	for _, marker := range []string{"updateinfo list --security", "updateinfo list security"} {
		if !strings.Contains(scanScript, marker) {
			t.Fatalf("采集脚本缺少公告列表回退链: %s", marker)
		}
	}
	// 反向断言：绝不能用 list --with-cve —— dnf 官方语义是「用 CVE 编号替代公告编号打印」，
	// 公告号列会被整个换掉（线上踩过：计划表生成 dnf upgrade --advisory=CVE-… 跑不通）
	if strings.Contains(scanScript, "--with-cve") {
		t.Fatal("采集脚本不得使用 --with-cve（会替换公告编号列）；CVE 映射走 ADVREF 段")
	}
	// CVE 映射段：updateinfo info + 宿主机侧 awk 提取（兼容 dnf 的 Name/References 与 yum 的 Update ID/CVEs）
	for _, marker := range []string{"===ADVREF===", "updateinfo info", "Name|Update ID", "References|CVEs", "awk"} {
		if !strings.Contains(scanScript, marker) {
			t.Fatalf("采集脚本缺少 CVE 映射段要素: %s", marker)
		}
	}
	// 铁律：远程脚本不得出现删除/重启类命令（扫描是纯只读，执行只许升级——见 exec_test.go）。
	// 唯一豁免：/var/run/reboot-required 是 Debian/Ubuntu 的标准**只读标记文件**（检测待重启），
	// 不含任何重启动作——先剔掉该字面量再查 forbidden 词。
	s := strings.ReplaceAll(scanScript, "reboot-required", "")
	for _, forbidden := range []string{
		"install ", "upgrade ", "remove ", "yum update ", "dnf update ",
		"reboot", "shutdown", "poweroff", "halt", "systemctl", "rm ", "rm -", "rmdir", "unlink", "erase",
	} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("采集脚本必须是只读的，出现写/删除/重启类关键字: %q", forbidden)
		}
	}
}

// TestParseScanOutputMetaMissing 仓库没同步 updateinfo 公告（内网镜像常见）：
// MetaMissing 必须置位、check-update 语义要捕捉 —— 否则「无法判定」会被误报成「已是最新」。
func TestParseScanOutputMetaMissing(t *testing.T) {
	out := "===OS===\nrocky|9.6||Rocky Linux 9.6 (Blue Onyx)\n===PM===\ndnf\n" +
		"===UPDATEMETA===\nNo advisory information available\n===\n" +
		"===UPDATES===\n===CHECKUPDATE===\nyes\n===DONE==="
	p := ParseScanOutput(out)
	if !p.MetaMissing || p.Pending != "yes" || len(p.Advisories) != 0 {
		t.Fatalf("元数据缺失场景解析不对: %+v", p)
	}

	// 公告段有输出但没一行能识别：Samples 捕前几行、行数要计上（排查输出格式差异用）
	odd := ParseScanOutput("===OS===\nrhel|9.3||RHEL\n===PM===\ndnf\n===UPDATEMETA===\nSecurity: 3\n===UPDATES===\nLast metadata expiration check: 1:23:45 ago on Wed.\n===CHECKUPDATE===\nno\n===DONE===")
	if len(odd.Samples) == 0 || odd.UpdatesLines != 1 || len(odd.Advisories) != 0 || odd.Pending != "no" || odd.MetaMissing {
		t.Fatalf("未识别样例场景解析不对: %+v", odd)
	}
}

// TestScanScriptProbes 脚本必须包含元数据探测与 check-update 语义（防回退：只跑 updateinfo
// 而不探测公告数据是否缺失，是「啥都没扫出来」的根因）。
func TestScanScriptProbes(t *testing.T) {
	for _, marker := range []string{"===UPDATEMETA===", "===CHECKUPDATE===", "check-update", "LC_ALL=C", "updateinfo summary"} {
		if !strings.Contains(scanScript, marker) {
			t.Fatalf("采集脚本缺少探测项 %s", marker)
		}
	}
}

// TestScanScriptRebootProbe 待重启探测（用户口径「需要重启的则提示需要重启，并且显示待重启」）：
// needs-restarting -r（**只读检测命令**，不重启任何东西，不违「远程不得执行重启」铁律）优先，
// 运行内核 vs 最新安装内核比对兜底；===REBOOT=== 段 yes/no 解析。
func TestScanScriptRebootProbe(t *testing.T) {
	for _, marker := range []string{"===REBOOT===", "needs-restarting -r", "uname -r", "rpm -q kernel"} {
		if !strings.Contains(scanScript, marker) {
			t.Fatalf("采集脚本缺少待重启探测要素: %s", marker)
		}
	}
	yes := ParseScanOutput("===OS===\nrocky|9.6||Rocky\n===PM===\ndnf\n===REBOOT===\nyes\n===CHECKUPDATE===\nno\n===DONE===")
	if !yes.RebootRequired {
		t.Fatal("REBOOT=yes 应置位 RebootRequired")
	}
	no := ParseScanOutput("===OS===\nrocky|9.6||Rocky\n===PM===\ndnf\n===REBOOT===\nno\n===DONE===")
	if no.RebootRequired {
		t.Fatal("REBOOT=no 不应置位")
	}
}

// TestParseScanOutputAptSecurity Debian/Ubuntu（apt）解析：只认来自 -security 仓库的可升级行
// （本地没有 USN/DSA 公告库，包粒度是最可靠的本地口径）；upgradable from 提供当前版本；
// -updates/-backports 等非安全仓库不产生计划行；杂讯行交给 Samples。
func TestParseScanOutputAptSecurity(t *testing.T) {
	out := "===OS===\nubuntu|22.04||Ubuntu 22.04.4 LTS\n===PM===\napt-get\n===UPDATEMETA===\napt 2.4.11 (amd64)\n" +
		"===UPDATES===\n" +
		"Listing...\n" +
		"libc6/jammy-security 2.35-0ubuntu3.9 amd64 [upgradable from: 2.35-0ubuntu3.1]\n" +
		"openssl/jammy-updates 3.0.2-0ubuntu1.18 amd64 [upgradable from: 3.0.2-0ubuntu1.15]\n" +
		"linux-image-5.15.0-119-generic/jammy-security,jammy-updates 5.15.0-119.129 amd64 [upgradable from: 5.15.0-113.123]\n" +
		"curl/jammy-security 7.81.0-1ubuntu1.16 amd64 [upgradable from: 7.81.0-1ubuntu1.15]\n" +
		"===REBOOT===\nyes\n===CHECKUPDATE===\nyes\n===DONE==="
	p := ParseScanOutput(out)
	if len(p.Advisories) != 3 {
		t.Fatalf("应解析出 3 条安全更新（排除 -updates 的 openssl 与 Listing 杂讯）: %+v", p.Advisories)
	}
	a0 := p.Advisories[0]
	if a0.ID != "libc6" || a0.Kind != "APT" || a0.Package != "libc6" ||
		a0.Fixed != "2.35-0ubuntu3.9" || a0.Installed != "2.35-0ubuntu3.1" || a0.Severity != "Unknown" {
		t.Fatalf("libc6 行解析不对: %+v", a0)
	}
	// 多仓库（-security 与 -updates 并列）命中即算安全；当前/目标版本照抄
	a2 := p.Advisories[2]
	if a2.Package != "curl" || a2.Installed != "7.81.0-1ubuntu1.15" || a2.Fixed != "7.81.0-1ubuntu1.16" {
		t.Fatalf("curl 行解析不对: %+v", a2)
	}
	if !p.RebootRequired {
		t.Fatal("apt 分支 /var/run/reboot-required 探测的 yes 应置位 RebootRequired")
	}
}

// TestScanScriptAptProbe apt 分支脚本要素：apt list --upgradable（-security 判定依赖原始行）
// 与标准待重启标记文件；apt 覆盖安装不承担 rpm/dnf 专属动作之外的写操作（铁律见 forbidden 断言）。
func TestScanScriptAptProbe(t *testing.T) {
	for _, marker := range []string{"apt-get", "apt list --upgradable", "/var/run/reboot-required", "apt-get --version"} {
		if !strings.Contains(scanScript, marker) {
			t.Fatalf("采集脚本缺少 apt 分支要素: %s", marker)
		}
	}
}

// TestRestartHintAptNames restartHint 覆盖 Debian/Ubuntu 内核与基础库包名（宁多提示不遗漏）。
func TestRestartHintAptNames(t *testing.T) {
	for _, pkg := range []string{"linux-image-5.15.0-119-generic", "linux-modules-5.15.0-119-generic", "linux-generic", "libc6", "libssl3", "libssl1.1"} {
		if !restartHint(pkg) {
			t.Fatalf("%s 应提示重启（apt 口径）", pkg)
		}
	}
	if restartHint("curl") || restartHint("vim") {
		t.Fatal("普通 apt 包不该提示重启")
	}
}

// TestParseAdvisoryLineRealWorld 线上实测行与脏数据变体（用户实测踩过「真实行被判定未识别」）：
// 颜色码包裹、前后空白、行内任意位置的公告编号都必须认出；NEVRA 拆不动也保留半成品行。
func TestParseAdvisoryLineRealWorld(t *testing.T) {
	cases := []struct {
		line, id, pkg, sev string
	}{
		{"RHSA-2026:18597 Low/Sec. NetworkManager-1.54.3-2.el9.x86_64", "RHSA-2026:18597", "NetworkManager", "Low"},
		{"\x1b[31mRHSA-2026:18597\x1b[0m Low/Sec. NetworkManager-1.54.3-2.el9.x86_64", "RHSA-2026:18597", "NetworkManager", "Low"},
		{"  RHSA-2026:63200   Critical/Sec.   kernel-5.14.0-427.42.1.el9_4.x86_64  ", "RHSA-2026:63200", "kernel", "Critical"},
		// 全角冒号与粘连前缀（线上踩过「肉眼正常却过不了正则」的字节级差异）：
		// 归一化会把同形字符转成 ASCII，编号以归一后形态透传
		{"RHSA-2026：18597 Low/Sec. NetworkManager-1.54.3-2.el9.x86_64", "RHSA-2026:18597", "NetworkManager", "Low"},
		{"xRHSA-2026:18597 Low/Sec. glibc-2.34-3.el9.x86_64", "RHSA-2026:18597", "glibc", "Low"},
		{"CVE-2024-2961 Important/Sec. glibc-2.28-164.el8.x86_64", "CVE-2024-2961", "glibc", "Important"},
		// RHEL 系各家公告前缀都要认（线上踩过：Rocky 是 RLSA-，只找 RHSA 导致一条都解析不出来）
		{"RLSA-2026:18597 Low/Sec. NetworkManager-1:1.54.3-2.el9.x86_64", "RLSA-2026:18597", "NetworkManager", "Low"},
		{"ALSA-2024:0152 Important/Sec. kernel-5.14.0-427.13.1.el9_4.x86_64", "ALSA-2024:0152", "kernel", "Important"},
		{"ELSA-2024-1234 Moderate/Sec. openssl-3.0.7-27.0.3.el9_4.x86_64", "ELSA-2024-1234", "openssl", "Moderate"},
	}
	for _, c := range cases {
		adv, ok := parseAdvisoryLine(c.line)
		if !ok || adv.ID != c.id || adv.Package != c.pkg || adv.Severity != c.sev {
			t.Fatalf("真实行解析不对: line=%q got=%+v ok=%v", c.line, adv, ok)
		}
	}
	// NEVRA 拆不动：保留行（包名原样、修复版本留空），不把公告丢掉
	adv, ok := parseAdvisoryLine("RHSA-2026:1 Moderate/Sec. weird-token")
	if !ok || adv.Package != "weird-token" || adv.Fixed != "" {
		t.Fatalf("NEVRA 拆不动时应保留半成品行: %+v ok=%v", adv, ok)
	}
}

// TestParseScanOutputANSIDirty 整段输出带颜色码（dnf.conf color=always 等）：
// ParseScanOutput 入口统一剥掉后再解析。
func TestParseScanOutputANSIDirty(t *testing.T) {
	out := "===OS===\nrocky|9.6||Rocky\n===PM===\ndnf\n===UPDATEMETA===\nSecurity: 1\n" +
		"===UPDATES===\n\x1b[31mRHSA-2026:18597\x1b[0m Low/Sec. NetworkManager-1.54.3-2.el9.x86_64\n" +
		"===CHECKUPDATE===\nyes\n===DONE==="
	p := ParseScanOutput(out)
	if len(p.Advisories) != 1 || p.Advisories[0].ID != "RHSA-2026:18597" || p.Advisories[0].Package != "NetworkManager" {
		t.Fatalf("颜色码行应被剥掉后正常解析: %+v", p.Advisories)
	}
}

// TestParseScanOutputScreenshotLines 用户截图里的三行原文（Rocky 9 / dnf 输出，含 epoch）：
// 整段输出走一遍 ParseScanOutput，三行必须全部解析成公告（本地已验证可解析，
// 若线上仍失败，说明线上字节与肉眼不一致 —— 错误信息里的 hex 预览会给出字节级证据）。
func TestParseScanOutputScreenshotLines(t *testing.T) {
	out := "===OS===\nrocky|9.6||Rocky Linux 9.6 (Blue Onyx)\n===PM===\ndnf\n===UPDATEMETA===\nSecurity: 926\n" +
		"===UPDATES===\n" +
		"RLSA-2026:18597 Low/Sec.       NetworkManager-1:1.54.3-2.el9.x86_64\n" +
		"RLSA-2026:58572 Moderate/Sec. NetworkManager-1:1.54.3-5.el9_8.x86_64\n" +
		"RLSA-2026:18597 Low/Sec. NetworkManager-libnm-1:1.54.3-2.el9.x86_64\n" +
		"===CHECKUPDATE===\nyes\n===DONE==="
	p := ParseScanOutput(out)
	if len(p.Advisories) != 3 {
		t.Fatalf("截图原文应解析出 3 条公告，实际 %d: %+v", len(p.Advisories), p.Advisories)
	}
	a := p.Advisories[1]
	if a.ID != "RLSA-2026:58572" || a.Package != "NetworkManager" || a.Fixed != "1.54.3-5.el9_8" || a.Severity != "Moderate" {
		t.Fatalf("第二条解析不对: %+v", a)
	}
}

// TestParseAdvisoryLineHomoglyphs 全角同形字符归一：全角字母/数字/冒号/连字符
// 肉眼与 ASCII 无异，但会破坏一切 ASCII 判断 —— 归一后必须正常解析。
func TestParseAdvisoryLineHomoglyphs(t *testing.T) {
	adv, ok := parseAdvisoryLine("ＲＨＳＡ－２０２６：１８５９７ Low/Sec. NetworkManager-1:1.54.3-2.el9.x86_64")
	if !ok || adv.ID != "RHSA-2026:18597" || adv.Package != "NetworkManager" || adv.Fixed != "1.54.3-2.el9" {
		t.Fatalf("全角变体应归一后解析: %+v ok=%v", adv, ok)
	}
	// 破折号家族（en/em dash）在连字符位置也要归一
	adv2, ok2 := parseAdvisoryLine("RHSA–2026:18597 Low/Sec. glibc-2.34-3.el9.x86_64")
	if !ok2 || adv2.ID != "RHSA-2026:18597" {
		t.Fatalf("en dash 应归一为连字符: %+v ok=%v", adv2, ok2)
	}
}

// TestParseScanOutputKeepsRawSamples 归一前的原始字节样本要保留（hex 证据用）：
// 归一后的 Samples 用来展示，RawSamples 必须还原真实字节。
func TestParseScanOutputKeepsRawSamples(t *testing.T) {
	out := "===OS===\nrocky|9.6||Rocky\n===PM===\ndnf\n===UPDATEMETA===\nSecurity: 1\n" +
		"===UPDATES===\nＲＨＳＡ－２０２６：１８５９７ Low/Sec. glibc-2.34-3.el9.x86_64\n===CHECKUPDATE===\nyes\n===DONE==="
	p := ParseScanOutput(out)
	if len(p.Advisories) != 1 || p.Advisories[0].ID != "RHSA-2026:18597" {
		t.Fatalf("归一后应解析出公告: %+v", p.Advisories)
	}
	if len(p.RawSamples) != 1 || !strings.HasPrefix(p.RawSamples[0], "Ｒ") {
		t.Fatalf("RawSamples 必须保留归一前的原始字节: %q", p.RawSamples)
	}
}

// TestParseAdvisoryLineWithCVE --with-cve 行的 CVE 列解析（用户口径「阿里云会显示 CVE 编号」）：
// CVE 编号整行正则抓取——单个、逗号分隔多枚、大小写混写都要认；老口径无 CVE 行为空。
func TestParseAdvisoryLineWithCVE(t *testing.T) {
	cases := []struct {
		line string
		want []string
	}{
		{"RLSA-2025:10379 Important/Sec. CVE-2024-53104 kernel-modules-5.14.0-570.25.1.el9_6.x86_64",
			[]string{"CVE-2024-53104"}},
		{"RHSA-2024:4251 Important/Sec. CVE-2024-2961,CVE-2024-2962 glibc-2.28-164.el8.x86_64",
			[]string{"CVE-2024-2961", "CVE-2024-2962"}},
		{"RHSA-2024:4251 Important/Sec. cve-2024-2961,CVE-2024-2962 glibc-2.28-164.el8.x86_64",
			[]string{"CVE-2024-2961", "CVE-2024-2962"}}, // 小写 & 混排统一为大写、去重
		{"RHSA-2023:0001 Low/Sec. bash-0:4.2.46-62.el7_9.x86_64", nil}, // 老口径无 CVE 列
	}
	for _, c := range cases {
		adv, ok := parseAdvisoryLine(c.line)
		if !ok {
			t.Fatalf("行应被解析: %q", c.line)
		}
		if strings.Join(adv.CVEs, ",") != strings.Join(c.want, ",") {
			t.Fatalf("CVE 解析不对: line=%q got=%v want=%v", c.line, adv.CVEs, c.want)
		}
	}
	// 整段输出：CVE 跟随公告行落位
	out := "===OS===\nrocky|9.6||Rocky\n===PM===\ndnf\n===UPDATEMETA===\nSecurity: 1\n" +
		"===UPDATES===\nRLSA-2025:10379 Important/Sec. CVE-2024-53104 kernel-modules-5.14.0-570.25.1.el9_6.x86_64\n" +
		"===CHECKUPDATE===\nyes\n===DONE==="
	p := ParseScanOutput(out)
	if len(p.Advisories) != 1 || len(p.Advisories[0].CVEs) != 1 || p.Advisories[0].CVEs[0] != "CVE-2024-53104" {
		t.Fatalf("整段输出 CVE 落位不对: %+v", p.Advisories)
	}
}

// TestParseScanOutputAdvRefs CVE 映射段（===ADVREF===，宿主机 awk 提取的「公告号|引用」）：
// 引用原文可能是 CVE 编号/逗号列表/redhat 的 CVE URL；同一公告多行要合并去重；
// 映射按公告号回填到 Advisories，抓不到的公告 CVE 为空（老系统退化）。
func TestParseScanOutputAdvRefs(t *testing.T) {
	out := "===OS===\nrocky|9.6||Rocky\n===PM===\ndnf\n===UPDATEMETA===\nSecurity: 2\n" +
		"===UPDATES===\n" +
		"RLSA-2025:10379 Important/Sec. kernel-modules-5.14.0-570.25.1.el9_6.x86_64\n" +
		"RLSA-2025:9999 Low/Sec. curl-7.76.1-31.el9.x86_64\n" +
		"===ADVREF===\n" +
		"RLSA-2025:10379|CVE-2024-53104\n" +
		"RLSA-2025:10379|https://access.redhat.com/security/cve/CVE-2024-53105 https://access.redhat.com/security/cve/CVE-2024-53104\n" +
		"RLSA-2025:10379|CVE-2024-53104,CVE-2024-53106\n" +
		"===CHECKUPDATE===\nyes\n===DONE==="
	p := ParseScanOutput(out)
	if len(p.Advisories) != 2 {
		t.Fatalf("公告数不对: %+v", p.Advisories)
	}
	got := strings.Join(p.Advisories[0].CVEs, ",")
	if got != "CVE-2024-53104,CVE-2024-53105,CVE-2024-53106" {
		t.Fatalf("CVE 映射合并去重不对: %q", got)
	}
	if len(p.Advisories[1].CVEs) != 0 {
		t.Fatalf("无映射的公告 CVE 应为空: %+v", p.Advisories[1])
	}
	// 未识别的引用（bugzilla 等非 CVE）不进列表
	p2 := ParseScanOutput("===OS===\nrocky|9.6||Rocky\n===PM===\ndnf\n===UPDATEMETA===\nSecurity: 1\n" +
		"===UPDATES===\nRLSA-2025:1 Low/Sec. curl-7.76.1-31.el9.x86_64\n" +
		"===ADVREF===\nRLSA-2025:1|https://bugzilla.redhat.com/show_bug.cgi?id=123456\n" +
		"===DONE===")
	if len(p2.AdvRefs) != 0 || len(p2.Advisories[0].CVEs) != 0 {
		t.Fatalf("非 CVE 引用不应进映射: %+v", p2.AdvRefs)
	}
}
