// rules.go 规则层：把采集段落解析成结构化发现项。
//
// 这一层的铁律是**纯函数**——输入固定文本、输出固定判定，喂样例就能单测，
// 绝不发起 IO。AI 层（ai.go）是它的增强而不是依赖：AI 挂了，这里的判定照常出报告。
//
// 阈值口径（v1 内置，后续做配置）：同源 IP 失败登录 ≥5 warn / ≥20 danger；
// root 密码直连成功即 danger。判定宁保守不虚报——每条 danger 都会推到人面前。
package hostsec

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Finding 一条审计发现。
type Finding struct {
	Module   string   `json:"module"`             // 审计设施 / 登录 / 账户 / 提权 / 持久化 / 网络 / 进程与文件 / 命令历史
	Level    string   `json:"level"`              // danger / warn / info / ok
	Title    string   `json:"title"`              // 一句话结论
	Detail   string   `json:"detail,omitempty"`   // 补充说明（数字、范围）
	Evidence []string `json:"evidence,omitempty"` // 证据原文（截断采样，人要能点开核对）
	Advice   string   `json:"advice,omitempty"`   // 建议（只给命令文本，平台不代执行）
}

// levelRank 排序权重：越严重越靠前。
func levelRank(l string) int {
	switch l {
	case "danger":
		return 4
	case "warn":
		return 3
	case "info":
		return 2
	case "ok":
		return 1
	}
	return 0
}

// SortFindings 按等级降序（同级保持产出顺序——sort.Stable）。
func SortFindings(fs []Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		return levelRank(fs[i].Level) > levelRank(fs[j].Level)
	})
}

// clip 证据行截断：日志行可能巨长，展示层只需要认得出。
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + " …"
	}
	return s
}

// evidence 取 out 的非空行里挑样本，最多 max 行、每行 200 rune。
func evidence(out string, max int) []string {
	var es []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		es = append(es, clip(l, 200))
		if len(es) >= max {
			break
		}
	}
	return es
}

// osRelease 采集端 OS 段。新版四段：ID|VERSION_ID|PLATFORM_ID|PRETTY_NAME；
// 旧版两段 ID|PRETTY_NAME（历史快照）也兼容 —— 老报告的判定不能因为字段变了就失灵。
type osRelease struct {
	ID         string
	VersionID  string
	PlatformID string
	Pretty     string
}

// parseOSRelease 解析 OS 段。四段与两段都支持；VERSION_ID 去掉引号。
func parseOSRelease(raw string) osRelease {
	var o osRelease
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return o
	}
	parts := strings.SplitN(raw, "|", 4)
	o.ID = strings.ToLower(strings.TrimSpace(parts[0]))
	if len(parts) == 2 {
		o.Pretty = strings.TrimSpace(parts[1])
		return o
	}
	if len(parts) >= 3 {
		o.VersionID = strings.Trim(strings.TrimSpace(parts[1]), `"'`)
		o.PlatformID = strings.Trim(strings.TrimSpace(parts[2]), `"'`)
	}
	if len(parts) >= 4 {
		o.Pretty = strings.TrimSpace(parts[3])
	}
	return o
}

// osVersionInPretty 旧采集端只有 PRETTY_NAME（如 “CentOS Linux 7 (Core)”）：
// 从发行版名里抠主版本，保证历史快照也能做版本分支。
var osVersionInPretty = regexp.MustCompile(`(?i)(?:centos|red hat|rhel|rocky|almalinux|oracle linux|alibaba cloud linux|anolis)[^\d]{0,20}(\d+)`)

// major 主版本号：先取 VERSION_ID 的前导数字，再从 PLATFORM_ID（platform:el8）兜底，
// 最后从 PRETTY_NAME 兜底（兼容旧采集端）。
func (o osRelease) major() int {
	if n := leadingInt(o.VersionID); n > 0 {
		return n
	}
	l := strings.ToLower(o.PlatformID)
	if i := strings.Index(l, "el"); i >= 0 {
		if n := leadingInt(l[i+2:]); n > 0 {
			return n
		}
	}
	if m := osVersionInPretty.FindStringSubmatch(o.Pretty); len(m) > 1 {
		return leadingInt(m[1])
	}
	return 0
}

// family 归到 RHEL 大版本（el6…el10）；版本不明返回空串（此时只按 ID 走通用建议）。
// Alibaba Cloud Linux 3 是 EL8 兼容、Anolis 23 是 EL9 兼容 —— 它们的 VERSION_ID 不是 RHEL 大版本号。
func (o osRelease) family(id string) string {
	if id == "" {
		id = o.ID
	}
	switch id {
	case "alinux":
		return "el8"
	case "anolis":
		if o.major() >= 23 {
			return "el9"
		}
		if o.major() == 8 {
			return "el8"
		}
	}
	switch o.major() {
	case 6, 7, 8, 9, 10:
		return "el" + strconv.Itoa(o.major())
	}
	return ""
}

// leadingInt 取字符串前导数字（"9.4"→9、"23.0"→23），非数字即停。
func leadingInt(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// collectionIdentity 采集身份：优先 COLLECT 段（新版），回退 PRIV 段的 collect-as（老采集端）。
func collectionIdentity(sec sections) (user string, uid int) {
	for _, l := range splitLines(sec.Get("COLLECT")) {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "user: "):
			user = strings.TrimSpace(strings.TrimPrefix(t, "user: "))
		case strings.HasPrefix(t, "uid: "):
			uid, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(t, "uid: ")))
		}
	}
	if user == "" {
		for _, l := range splitLines(sec.Get("PRIV")) {
			t := strings.TrimSpace(l)
			if !strings.HasPrefix(t, "collect-as: ") {
				continue
			}
			for _, f := range strings.Fields(strings.TrimPrefix(t, "collect-as:")) {
				if strings.HasPrefix(f, "uid=") {
					uid, _ = strconv.Atoi(strings.TrimPrefix(f, "uid="))
				} else if user == "" {
					user = f
				}
			}
		}
	}
	return user, uid
}

// BuildFindings 汇总全部模块的判定。osID 用于给安装建议选包管理器。
func BuildFindings(sec sections, osID string) []Finding {
	fs := []Finding{}
	fs = append(fs, infraFindings(sec, osID)...)
	fs = append(fs, lifecycleFindings(sec)...)
	fs = append(fs, clusterFindings(sec)...)
	fs = append(fs, histSharingFindings(sec)...)
	fs = append(fs, cmdAuditFindings(sec)...)
	fs = append(fs, loginFindings(sec)...)
	fs = append(fs, syslogFindings(sec)...)
	fs = append(fs, failedFindings(sec)...)
	fs = append(fs, accountFindings(sec)...)
	fs = append(fs, privFindings(sec)...)
	fs = append(fs, fsprivFindings(sec)...)
	fs = append(fs, sshFindings(sec)...)
	fs = append(fs, firewallFindings(sec)...)
	fs = append(fs, selinuxFindings(sec)...)
	fs = append(fs, pamFindings(sec)...)
	fs = append(fs, hardenFindings(sec)...)
	fs = append(fs, cronFindings(sec)...)
	fs = append(fs, cronScriptFindings(sec)...)
	fs = append(fs, atFindings(sec)...)
	fs = append(fs, autostartFindings(sec)...)
	fs = append(fs, autostartRiskFindings(sec)...)
	fs = append(fs, trustFindings(sec)...)
	fs = append(fs, kernelFindings(sec)...)
	fs = append(fs, pkgFindings(sec)...)
	fs = append(fs, recentFindings(sec)...)
	fs = append(fs, netConnFindings(sec)...)
	fs = append(fs, containerFindings(sec)...)
	fs = append(fs, netFindings(sec)...)
	fs = append(fs, serviceFindings(sec)...)
	fs = append(fs, procFindings(sec)...)
	fs = append(fs, tmpFindings(sec)...)
	fs = append(fs, integrityFindings(sec)...)
	fs = append(fs, historyFindings(sec)...)
	SortFindings(fs)
	return fs
}

// ---------------- 审计设施（用户点名的第一优先：服务没开要先说出来） ----------------

// infraFindings 审计基础设施体检：auditd / syslog / journald / 认证日志可读性。
// 这组判定的意义：**采不到数据本身就是最重要的发现**——auditd 没开，
// 后面所有登录审计都是「没看见」，不等于「没发生」。
func infraFindings(sec sections, osID string) []Finding {
	var fs []Finding
	// 采集身份先于一切：非 root 时 btmp/shadow/sudoers/audit 日志/rpm 校验都拿不到，
	// 后面的“未发现”只能算没看见，不能算没有。
	if user, uid := collectionIdentity(sec); user != "" && uid != 0 {
		fs = append(fs, Finding{Module: "审计设施", Level: "warn",
			Title:  "非 root 采集：关键段不可读，报告不完整",
			Detail: "采集身份 " + user + "（uid=" + strconv.Itoa(uid) + "）。btmp、/etc/shadow、sudoers、audit 日志、rpm -Va 都需要 root；这些段为空不代表没有问题",
			Advice: "用 root 凭据重新分析（或在主机上 sudo -i 后确认命令可读），再看报告"})
	}

	auditd := sec.Get("AUDITD")
	lines := splitLines(auditd)
	active, enabled, installed := "unknown", "unknown", "unknown"
	for _, l := range lines {
		switch {
		case l == "active" || l == "inactive":
			active = l
		case l == "enabled" || l == "disabled":
			enabled = l
		case l == "installed" || l == "missing":
			installed = l
		}
	}
	rel := parseOSRelease(sec.Get("OS"))
	pkg := "dnf install -y "
	if rel.family(osID) == "el7" {
		pkg = "yum install -y " // CentOS/RHEL 7 没有 dnf
	}
	switch {
	case installed == "missing":
		fs = append(fs, Finding{Module: "审计设施", Level: "danger",
			Title:  "auditd 未安装：登录与系统调用审计没有在记录",
			Detail: "「没看见」不等于「没发生」——不装审计服务，爆破与提权行为不会留下任何痕迹",
			Advice: "安装：" + pkg + "audit；随后 systemctl enable --now auditd"})
	case active != "active":
		fs = append(fs, Finding{Module: "审计设施", Level: "danger",
			Title:  "auditd 未运行：当前没有在记录审计日志",
			Detail: "运行状态 " + active + "，自启状态 " + enabled,
			Advice: "systemctl enable --now auditd（开启自启并立即启动）"})
	case enabled != "enabled":
		fs = append(fs, Finding{Module: "审计设施", Level: "warn",
			Title:  "auditd 在运行但未设自启：重启后审计会静默失效",
			Advice: "systemctl enable auditd"})
	default:
		fs = append(fs, Finding{Module: "审计设施", Level: "ok",
			Title: "auditd 运行中且已设自启"})
	}

	syslog := sec.Get("SYSLOG")
	rsyslog := sectionHasActive(syslog)
	if !rsyslog && !strings.Contains(syslog, "journal: persistent") {
		fs = append(fs, Finding{Module: "审计设施", Level: "warn",
			Title:  "syslog 服务未运行且 journald 未持久化：重启后日志证据全部丢失",
			Detail: strings.ReplaceAll(syslog, "\n", "；"),
			Advice: "systemctl enable --now rsyslog；mkdir -p /var/log/journal && systemctl restart systemd-journald"})
	} else if !strings.Contains(syslog, "journal: persistent") {
		fs = append(fs, Finding{Module: "审计设施", Level: "warn",
			Title:  "journald 未持久化：日志只存内存，重启即丢",
			Advice: "mkdir -p /var/log/journal && systemctl restart systemd-journald"})
	} else if !rsyslog {
		fs = append(fs, Finding{Module: "审计设施", Level: "info",
			Title: "rsyslog/syslog-ng 未运行（依赖 journald 持久化留存日志）"})
	}

	auth := sec.Get("AUTHLOG")
	if auth == "" {
		fs = append(fs, Finding{Module: "审计设施", Level: "warn",
			Title:  "读不到 SSH 认证日志：登录审计不可用",
			Detail: "/var/log/secure 与 /var/log/auth.log 均不可读，journalctl 也没有输出（权限不足或日志服务未启用）",
			Advice: "用 root 凭据重试；确认 rsyslog 在运行且 journald 已持久化"})
	}
	return fs
}

// lifecycleFindings 发行版生命周期：EOL 等于没有安全更新，已知漏洞会永久可打。
// 这是“被攻破”的背景风险，优先级高于大多数单项配置。
func lifecycleFindings(sec sections) []Finding {
	raw := strings.TrimSpace(sec.Get("OS"))
	if raw == "" {
		return nil
	}
	o := parseOSRelease(raw)
	label := nonEmpty(o.Pretty, raw)
	major := o.major()
	mk := func(level, title, detail, advice string) []Finding {
		return []Finding{{Module: "生命周期", Level: level, Title: title, Detail: detail, Advice: advice}}
	}
	switch o.ID {
	case "centos":
		switch major {
		case 6:
			return mk("danger", "CentOS 6 已 EOL（2020-11-30）：无安全更新，且采集能力受限",
				label+"。CentOS 6 没有 systemd/新版工具，本平台多数段落无法采集",
				"尽快迁移到 Rocky/AlmaLinux 9/10；迁移前按取证流程保留现场")
		case 7:
			return mk("danger", "CentOS 7 已 EOL（2024-06-30）：不再有安全更新",
				label+"。生命周期结束后新披露的漏洞不会修复，被扫描/爆破只是时间问题",
				"迁移到 Rocky/AlmaLinux 9/10；迁移前先完成取证，不要把 EOL 机器直接暴露公网")
		case 8:
			return mk("danger", "CentOS 8 已 EOL（Linux 8：2021-12-31；Stream 8：2024-05-31）：不再有安全更新",
				label+"。CentOS Linux 8 与 Stream 8 都已停止维护",
				"迁移到 Rocky/AlmaLinux 9/10；迁移前先完成取证")
		case 0:
			return mk("info", "未识别 CentOS 版本：按通用基线分析",
				label+"（旧采集端没有 VERSION_ID，无法判断是否 EOL）",
				"在主机上执行 cat /etc/os-release 核对版本")
		}
	case "rhel":
		if major == 7 {
			return mk("warn", "RHEL 7 已进入 ELS（2024-06-30 起不再提供常规修复）",
				label+"。没有 ELS 订阅等同于 EOL：已知漏洞不再修复",
				"评估迁移到 RHEL/Rocky/AlmaLinux 9/10；迁移前先完成取证")
		}
	}
	return nil
}

// ---------------- 登录审计 ----------------

// bruteWarn / bruteDanger 爆破判定的失败次数阈值（v1 内置）。
const (
	bruteWarn   = 5
	bruteDanger = 20
)

// loginFindings 登录维度：爆破聚合、root 直连、成功登录采样。
func loginFindings(sec sections) []Finding {
	var fs []Finding

	// BTMP（失败登录）：按来源 IP 聚合计数
	btmp := sec.Get("BTMP")
	if strings.Contains(btmp, "cannot open") || strings.Contains(btmp, "Permission denied") {
		fs = append(fs, Finding{Module: "登录", Level: "info",
			Title:  "失败登录记录（btmp）不可读：需要 root 权限才能统计爆破",
			Detail: clip(btmp, 200)})
	} else if strings.TrimSpace(btmp) == "" {
		fs = append(fs, Finding{Module: "登录", Level: "ok",
			Title: "近期没有失败登录记录（btmp 为空）"})
	} else {
		byIP, total := aggregateLastB(btmp)
		fs = append(fs, Finding{Module: "登录", Level: "info",
			Title: fmt.Sprintf("失败登录 %d 次（采样窗口内），来自 %d 个来源", total, len(byIP))})
		for _, it := range topByCount(byIP, 5) {
			lv := "info"
			if it.Count >= bruteDanger {
				lv = "danger"
			} else if it.Count >= bruteWarn {
				lv = "warn"
			}
			if lv != "info" {
				fs = append(fs, Finding{Module: "登录", Level: lv,
					Title:    fmt.Sprintf("来源 %s 失败登录 %d 次，疑似爆破", it.IP, it.Count),
					Detail:   "阈值：≥" + strconv.Itoa(bruteWarn) + " 提示、≥" + strconv.Itoa(bruteDanger) + " 判定爆破",
					Evidence: evidence(btmp, 8),
					Advice:   "确认是否己方机器在改密码/配脚本；不是则在防火墙或 fail2ban 封禁该来源"})
			}
		}
	}

	// AUTHLOG：root 直连与认证方式
	auth := sec.Get("AUTHLOG")
	ra, rf, pubkey := countAuthLines(auth)
	if ra > 0 {
		fs = append(fs, Finding{Module: "登录", Level: "danger",
			Title:    fmt.Sprintf("root 使用密码成功登录 %d 次：爆破一旦得手就是直接 root", ra),
			Evidence: authLines(auth, "Accepted password", 5),
			Advice:   "改用密钥登录并在 sshd_config 设 PermitRootLogin prohibit-password（改完 reload sshd）"})
	}
	if rf >= bruteWarn {
		fs = append(fs, Finding{Module: "登录", Level: "warn",
			Title:    fmt.Sprintf("root 密码被尝试 %d 次：正在被爆破", rf),
			Evidence: authLines(auth, "Failed password", 5)})
	}
	if pubkey > 0 {
		fs = append(fs, Finding{Module: "登录", Level: "info",
			Title: fmt.Sprintf("密钥登录 %d 次（采样窗口内）", pubkey)})
	}

	// WTMP：成功登录采样（信息项，人要能扫一眼最近谁上过机器）
	if w := sec.Get("WTMP"); w != "" {
		fs = append(fs, Finding{Module: "登录", Level: "info",
			Title:    "最近成功登录采样",
			Evidence: evidence(w, 8)})
	}
	// WHO：当前在线会话（段存在但为空=确实没人登录；段缺失=老采集端，静默跳过）
	if w, ok := sec["WHO"]; ok {
		if strings.TrimSpace(w) == "" {
			fs = append(fs, Finding{Module: "登录", Level: "info", Title: "当前没有在线用户会话"})
		} else {
			fs = append(fs, Finding{Module: "登录", Level: "info",
				Title:    "当前在线会话（谁正连着这台机器）",
				Evidence: evidence(w, 8)})
		}
	}
	return fs
}

// ---------------- 系统日志（/var/log/messages：OOM、segfault、PAM 失败等系统性异常） ----------------

// authFailWarn PAM 认证失败次数超过它才从 info 升 warn。
const authFailWarn = 10

// syslogFindings 消费 MESSAGES 段，判定全是确定性模式，AI 只做增强不兜底。
// messages 里的 OOM / segfault / pam 失败是「主机被搞」的常见旁证：
// 恶意进程内存失控会 OOM、注入的二进制崩了会 segfault、本机提权会在 su 的 pam 行留痕。
//
// 采集无异常时**必须也出一条 ok**：之前干净就一条不产出，界面上整个模块消失，
// 用户以为「没查系统日志」——查过没问题与压根没查，必须能区分。
func syslogFindings(sec sections) []Finding {
	var fs []Finding
	msg := sec.Get("MESSAGES")
	src := ""
	var lines []string
	for _, l := range splitLines(msg) {
		if strings.HasPrefix(l, "source: ") {
			src = strings.TrimSpace(strings.TrimPrefix(l, "source: "))
			continue
		}
		lines = append(lines, l)
	}
	srcLabel := "来源未标注"
	if src != "" && src != "none" {
		srcLabel = "来源 " + src + "（最近 300 行）"
	}

	if len(lines) == 0 {
		// 读不到通常已被 infraFindings（服务未运行）解释；只有「服务在跑却没采到内容」值得单独说
		if src == "none" || sectionHasActive(sec.Get("SYSLOG")) {
			fs = append(fs, Finding{Module: "系统日志", Level: "warn",
				Title:  "没有读到系统日志内容（/var/log/messages 与 journalctl 都不可用）",
				Advice: "确认以 root 凭据采集；检查 messages 是否被改名轮转（messages-*）"})
		}
		return fs
	}

	if n, ev := matchLines(lines, "out of memory", "oom-kill", "killed process"); n > 0 {
		fs = append(fs, Finding{Module: "系统日志", Level: "danger",
			Title:    fmt.Sprintf("内核 OOM killer 触发 %d 次：有进程内存失控", n),
			Detail:   srcLabel,
			Evidence: ev,
			Advice:   "结合进程清单定位内存大户；陌生路径进程按入侵处置（清持久化再杀）"})
	}
	if n, ev := matchLines(lines, "segfault at"); n > 0 {
		fs = append(fs, Finding{Module: "系统日志", Level: "warn",
			Title:    fmt.Sprintf("段错误（segfault）%d 次：程序崩溃，也可能是植入的二进制异常退出", n),
			Detail:   srcLabel,
			Evidence: ev,
			Advice:   "看崩溃路径是否陌生；陌生路径优先排查 cron / systemd unit / rc.local"})
	}
	if n, ev := matchLines(lines, "authentication failure"); n > 0 {
		lv := "info"
		if n >= authFailWarn {
			lv = "warn"
		}
		fs = append(fs, Finding{Module: "系统日志", Level: lv,
			Title:    fmt.Sprintf("PAM 认证失败 %d 次（su / 本机登录）：确认是否己方操作", n),
			Detail:   srcLabel,
			Evidence: ev,
			Advice:   "短窗口内集中出现且 user=root 时要当心本机提权尝试"})
	}

	// 采到内容且无异常：出 ok 项自证「查过」，顺便把数据源与样本量摆出来
	if len(fs) == 0 {
		fs = append(fs, Finding{Module: "系统日志", Level: "ok",
			Title:  fmt.Sprintf("系统日志已采集 %d 行，未发现 OOM / segfault / PAM 认证失败", len(lines)),
			Detail: srcLabel + "；判定模式：内核内存、段错误、PAM 认证失败"})
	}
	return fs
}

// failedFindings 失败的服务（稳定性）：systemd 单元进入 failed 通常是崩溃循环或启动即挂，
// 是不稳定最直接的信号。段不存在（老采集端）时静默跳过，不改变既有报告结构。
func failedFindings(sec sections) []Finding {
	out, ok := sec["FAILED"]
	if !ok {
		return nil
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return []Finding{{Module: "稳定性", Level: "info",
			Title: "未采集到失败服务清单", Detail: "systemctl 不可用或无 systemd（CentOS 6 类老系统）"}}
	}
	var rows []string
	listed := -1
	for _, l := range splitLines(out) {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if i := strings.Index(l, " loaded units listed"); i > 0 {
			if n, err := strconv.Atoi(strings.TrimSpace(l[:i])); err == nil {
				listed = n
			}
			continue
		}
		if strings.Contains(l, ".service") && strings.Contains(l, "failed") {
			rows = append(rows, clip(l, 200))
		}
	}
	n := listed
	if n < 0 {
		n = len(rows)
	}
	if n == 0 {
		return []Finding{{Module: "稳定性", Level: "ok", Title: "没有被标记为失败的服务"}}
	}
	lv := "warn"
	if n >= 3 {
		lv = "danger"
	}
	ev := rows
	if len(ev) > 8 {
		ev = ev[:8]
	}
	return []Finding{{Module: "稳定性", Level: lv,
		Title:    fmt.Sprintf("%d 个服务处于失败状态：可能崩溃循环或启动即挂", n),
		Detail:   "systemctl --failed 原始清单（结合系统日志判断崩溃模式）",
		Evidence: ev,
		Advice:   "systemctl status <unit> 查看失败原因，与 OOM/崩溃日志对照"}}
}

// ---------------- SSH 生效配置（Rocky 9/10 用 sshd_config.d drop-in，必须看 sshd -T 生效值） ----------------

// sshFindings SSH 配置体检：只报「鲜明危险」的**生效值**（sshd -T），其余原文交给 AI 融合分析。
func sshFindings(sec sections) []Finding {
	out, ok := sec["SSH"]
	if !ok {
		return nil
	}
	lineOf := func(key string) string {
		for _, l := range splitLines(out) {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), key+" ") {
				return clip(l, 200)
			}
		}
		return ""
	}
	valOf := func(key string) string {
		l := lineOf(key)
		if l == "" {
			return ""
		}
		f := strings.Fields(l)
		if len(f) < 2 {
			return ""
		}
		return strings.ToLower(f[1])
	}
	var fs []Finding
	if valOf("permitrootlogin") == "yes" {
		fs = append(fs, Finding{Module: "SSH", Level: "warn",
			Title:    "SSH 允许 root 直接登录（PermitRootLogin yes）",
			Evidence: []string{lineOf("permitrootlogin")},
			Advice:   "改为 prohibit-password（仅密钥），日常用普通账户 + sudo"})
	}
	if valOf("permitemptypasswords") == "yes" {
		fs = append(fs, Finding{Module: "SSH", Level: "danger",
			Title:    "SSH 允许空密码登录（PermitEmptyPasswords yes）",
			Evidence: []string{lineOf("permitemptypasswords")},
			Advice:   "立即改为 no，并核查空密码账户（见账户模块）"})
	}
	if valOf("passwordauthentication") == "yes" {
		fs = append(fs, Finding{Module: "SSH", Level: "info",
			Title:    "SSH 允许密码登录（PasswordAuthentication yes）：爆破面比纯密钥大",
			Evidence: []string{lineOf("passwordauthentication")}})
	}
	if valOf("x11forwarding") == "yes" {
		fs = append(fs, Finding{Module: "SSH", Level: "info",
			Title:    "SSH 开启 X11Forwarding（无图形需求时按加固基线应关）",
			Evidence: []string{lineOf("x11forwarding")}})
	}
	if len(fs) == 0 {
		if strings.TrimSpace(out) == "" {
			fs = append(fs, Finding{Module: "SSH", Level: "info", Title: "未采集到 SSH 配置",
				Detail: "sshd -T 不可用且 sshd_config 不可读"})
		} else {
			fs = append(fs, Finding{Module: "SSH", Level: "ok", Title: "SSH 关键项未见危险配置"})
		}
	}
	return fs
}

// ---------------- 防火墙 / SELinux（RHEL 系默认开启，被关掉是重大降级） ----------------

// firewallFindings 防火墙状态：firewalld 明确未跑/未自启时提醒；nft/iptables 兜底素材交 AI。
func firewallFindings(sec sections) []Finding {
	out, ok := sec["FIREWALL"]
	if !ok {
		return nil
	}
	lower := strings.ToLower(out)
	first := ""
	for _, l := range splitLines(out) {
		if t := strings.TrimSpace(l); t != "" && !strings.Contains(t, ":") {
			first = strings.ToLower(t)
			break
		}
	}
	switch {
	case strings.Contains(lower, "state: running") || first == "active":
		return []Finding{{Module: "防火墙", Level: "ok", Title: "防火墙在运行（firewalld）"}}
	case strings.Contains(lower, "state: not running") || first == "inactive":
		return []Finding{{Module: "防火墙", Level: "warn",
			Title:  "firewalld 未运行：监听端口直接暴露",
			Detail: "RHEL 系默认启用 firewalld，关闭通常是有意为之或未配置",
			Advice: "systemctl enable --now firewalld 后按最小放通原则配置"}}
	case strings.Contains(lower, "backend: nftables") || strings.HasPrefix(lower, "chain "):
		return []Finding{{Module: "防火墙", Level: "info",
			Title: "未使用 firewalld（nftables/iptables 规则见素材，交融合分析判断）"}}
	case strings.Contains(lower, "firewall: unknown"):
		return []Finding{{Module: "防火墙", Level: "info", Title: "未识别的防火墙后端",
			Detail: "firewalld / nft / iptables 都不可用"}}
	}
	return []Finding{{Module: "防火墙", Level: "info", Title: "防火墙状态不完整（素材供融合分析）"}}
}

// selinuxFindings SELinux 运行模式：RHEL 系默认 enforcing——Permissive/Disabled 是重大降级。
func selinuxFindings(sec sections) []Finding {
	out, ok := sec["SELINUX"]
	if !ok {
		return nil
	}
	mode := ""
	for _, l := range splitLines(out) {
		switch t := strings.TrimSpace(l); t {
		case "Enforcing", "Permissive", "Disabled":
			mode = t
		}
		if mode != "" {
			break
		}
	}
	switch mode {
	case "Enforcing":
		return []Finding{{Module: "SELinux", Level: "ok", Title: "SELinux 处于 Enforcing（RHEL 默认加固态）"}}
	case "Permissive":
		return []Finding{{Module: "SELinux", Level: "warn",
			Title:  "SELinux 处于 Permissive：策略违规只告警不拦截",
			Advice: "确认无残留 AVC 后 setenforce 1，并把 /etc/selinux/config 的 SELINUX 改回 enforcing"}}
	case "Disabled":
		return []Finding{{Module: "SELinux", Level: "danger",
			Title:  "SELinux 已关闭（Disabled）：RHEL 系数值最大的一层强制访问控制被关掉",
			Advice: "评估后恢复 enforcing（关闭通常为图省事，长期看是显著降权）"}}
	}
	return []Finding{{Module: "SELinux", Level: "info", Title: "未采集到 SELinux 状态",
		Detail: "getenforce 不可用（policycoreutils 缺失）"}}
}

// ---------------- 文件提权面（SUID/SGID、capabilities、/etc 异常权限） ----------------

// fsprivFindings 文件提权面：SUID/SGID 清单（素材给 AI 判别是否异常）、capabilities 非空提醒、
// /etc 下 world-writable / 无属主文件提醒。
func fsprivFindings(sec sections) []Finding {
	out, ok := sec["FSPRIV"]
	if !ok {
		return nil
	}
	groups := map[string][]string{}
	cur := ""
	for _, l := range splitLines(out) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "--- ") && strings.HasSuffix(t, " ---") {
			cur = strings.Trim(t, "- ")
			groups[cur] = []string{}
			continue
		}
		if cur != "" && t != "" {
			groups[cur] = append(groups[cur], clip(t, 200))
		}
	}
	suid, caps, odd := groups["SUID/SGID"], groups["capabilities"], groups["/etc world-writable / 无属主"]
	var fs []Finding
	if len(suid) > 0 {
		ev := suid
		if len(ev) > 8 {
			ev = ev[:8]
		}
		fs = append(fs, Finding{Module: "文件提权面", Level: "info",
			Title:    fmt.Sprintf("SUID/SGID 文件 %d 个（清单进素材，交融合分析判断是否异常）", len(suid)),
			Evidence: ev})
	}
	if len(caps) > 0 {
		ev := caps
		if len(ev) > 8 {
			ev = ev[:8]
		}
		fs = append(fs, Finding{Module: "文件提权面", Level: "warn",
			Title:    fmt.Sprintf("存在带 capabilities 的文件 %d 个（cap_* 提权面，正常系统通常为空）", len(caps)),
			Evidence: ev,
			Advice:   "getcap -r 核对来源，非必要用 setcap -r 移除"})
	}
	if len(odd) > 0 {
		ev := odd
		if len(ev) > 8 {
			ev = ev[:8]
		}
		fs = append(fs, Finding{Module: "文件提权面", Level: "warn",
			Title:    fmt.Sprintf("/etc 下存在 world-writable / 无属主文件 %d 个", len(odd)),
			Evidence: ev,
			Advice:   "核对来源：世界可写配置可被篡改、无属主文件常见于被删用户的残留"})
	}
	if len(fs) == 0 {
		if strings.TrimSpace(out) == "" {
			fs = append(fs, Finding{Module: "文件提权面", Level: "info", Title: "未采集到文件提权面数据",
				Detail: "find/getcap 不可用或超时"})
		} else {
			fs = append(fs, Finding{Module: "文件提权面", Level: "ok",
				Title: "未发现额外 capabilities 与 /etc 异常权限文件"})
		}
	}
	return fs
}

// ---------------- 登录防护（PAM）/ 内核加固 / 包完整性 ----------------

// pamFindings 登录防护：RHEL 9.2+/10 默认启用 pam_faillock——缺席通常是被改过。
func pamFindings(sec sections) []Finding {
	out, ok := sec["PAM"]
	if !ok {
		return nil
	}
	if strings.TrimSpace(out) == "" {
		return []Finding{{Module: "登录防护", Level: "info", Title: "未采集到 PAM 配置",
			Detail: "system-auth / password-auth / pwquality.conf 都不可读"}}
	}
	if strings.Contains(out, "pam_faillock") {
		return []Finding{{Module: "登录防护", Level: "ok", Title: "已启用登录失败锁定（pam_faillock）"}}
	}
	// EL7 用的是 pam_tally2（没有 authselect/faillock）；认不出来会把“已经配了锁定”误报成没有。
	if strings.Contains(out, "pam_tally2") {
		return []Finding{{Module: "登录防护", Level: "ok",
			Title:  "已启用登录失败锁定（pam_tally2，EL7）",
			Detail: "老版本 RHEL/CentOS 7 的 faillock 等价实现；确认 deny/unlock_time 符合要求"}}
	}
	advice := "authselect enable-feature with-faillock 后确认 system-auth/password-auth 出现 pam_faillock"
	if parseOSRelease(sec.Get("OS")).family("") == "el7" {
		advice = "authconfig --enablefaillock --update 后确认 system-auth/password-auth 出现 pam_tally2"
	}
	return []Finding{{Module: "登录防护", Level: "info",
		Title:  "未启用登录失败锁定：SSH 密码爆破没有锁定保护",
		Advice: advice}}
}

// hardenFindings 内核/加密加固抽查：报鲜明偏离项（RHEL 默认值的降级），其余素材交 AI。
func hardenFindings(sec sections) []Finding {
	out, ok := sec["HARDEN"]
	if !ok {
		return nil
	}
	get := func(name string) string {
		for _, l := range splitLines(out) {
			t := strings.TrimSpace(l)
			if strings.HasPrefix(t, name+" = ") {
				return strings.TrimSpace(strings.TrimPrefix(t, name+" = "))
			}
		}
		return ""
	}
	var fs []Finding
	if v := get("kernel.randomize_va_space"); v != "" && v != "2" {
		fs = append(fs, Finding{Module: "内核加固", Level: "warn",
			Title:  "ASLR 未处于完整开启（kernel.randomize_va_space=" + v + "，默认应为 2）",
			Advice: "sysctl -w kernel.randomize_va_space=2 并持久化到 /etc/sysctl.d/"})
	}
	if v := get("net.ipv4.tcp_syncookies"); v == "0" {
		fs = append(fs, Finding{Module: "内核加固", Level: "warn",
			Title:  "SYN flood 防护被关闭（net.ipv4.tcp_syncookies=0）",
			Advice: "sysctl -w net.ipv4.tcp_syncookies=1 并持久化"})
	}
	if v := get("kernel.dmesg_restrict"); v == "0" {
		fs = append(fs, Finding{Module: "内核加固", Level: "info",
			Title: "dmesg 未限制普通用户读取（kernel.dmesg_restrict=0）"})
	}
	if strings.Contains(out, "crypto-policies: LEGACY") {
		advice := "评估后切回 DEFAULT：update-crypto-policies --set DEFAULT"
		if parseOSRelease(sec.Get("OS")).family("") == "el7" {
			advice = "EL7 没有 crypto-policies：升级到 EL8+，或在应用侧禁用弱算法/弱协议"
		}
		fs = append(fs, Finding{Module: "内核加固", Level: "warn",
			Title:  "系统加密策略为 LEGACY：允许过时算法（crypto-policies）",
			Advice: advice})
	}
	if len(fs) == 0 {
		if strings.TrimSpace(out) == "" {
			fs = append(fs, Finding{Module: "内核加固", Level: "info", Title: "未采集到加固抽查数据"})
		} else {
			fs = append(fs, Finding{Module: "内核加固", Level: "ok", Title: "内核加固关键项未见异常"})
		}
	}
	return fs
}

// integrityFindings 包完整性抽查（rpm -Va 限时 45s、采集只保留大小/权限/属主/属组变化）：
// 输出非空 = 系统文件与包记录不一致（被改/被替换/升级残留），是入侵检测的经典信号。
//
// 用户口径（实测反馈）：「S......T. c /etc/ssh/sshd_config 这个是什么意思，似乎没写详细」——
// 判定必须自带解读：分类计数进标题、属性位含义进 Detail、每条证据前缀标注「配置/普通/缺失」。
func integrityFindings(sec sections) []Finding {
	out, ok := sec["INTEGRITY"]
	if !ok {
		return nil
	}
	// 探测行（新版采集端）：uid / rpm / flag / rc。空输出必须先看探测结果，
	// 否则非 root、rpm 4.11 不认 --nofiledigest、45s 超时都会被误判成“没有变化”。
	var lines []string
	var probe struct {
		seen, rpmSeen, rpmYes, rcSeen bool
		uid, rc                       int
	}
	for _, l := range splitLines(out) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "probe:") {
			probe.seen = true
			for _, f := range strings.Fields(strings.TrimPrefix(t, "probe:")) {
				switch {
				case strings.HasPrefix(f, "uid="):
					probe.uid, _ = strconv.Atoi(strings.TrimPrefix(f, "uid="))
				case strings.HasPrefix(f, "rpm="):
					probe.rpmSeen = true
					probe.rpmYes = strings.TrimPrefix(f, "rpm=") == "yes"
				case strings.HasPrefix(f, "rc="):
					probe.rc, _ = strconv.Atoi(strings.TrimPrefix(f, "rc="))
					probe.rcSeen = true
				}
			}
			continue
		}
		if t != "" {
			lines = append(lines, t)
		}
	}
	if probe.seen {
		if probe.rpmSeen && !probe.rpmYes {
			return []Finding{{Module: "完整性", Level: "info",
				Title:  "rpm 不可用：完整性无法校验",
				Detail: "主机上没有 rpm（或不在 PATH），本次没有可对比的包记录"}}
		}
		if probe.uid != 0 {
			return []Finding{{Module: "完整性", Level: "info",
				Title:  "非 root 采集：rpm -Va 无法校验，完整性未判定",
				Detail: "rpm -Va 需要读包数据库与全盘文件；uid=" + strconv.Itoa(probe.uid) + " 下结果不可信",
				Advice: "用 root 凭据重新分析；或在主机上以 root 手动执行 rpm -Va"}}
		}
		if probe.rcSeen && probe.rc == 124 {
			return []Finding{{Module: "完整性", Level: "warn",
				Title:  "rpm -Va 超过 45s 被终止：完整性校验未完成",
				Detail: "超时不能当作“没有变化”；本次只完成了部分校验",
				Advice: "在维护窗口以 root 手动执行完整 rpm -Va（不加 --nofiledigest）"}}
		}
	}
	if len(lines) == 0 {
		if probe.seen && probe.rcSeen && probe.rc != 0 {
			return []Finding{{Module: "完整性", Level: "info",
				Title:  fmt.Sprintf("rpm -Va 未返回可判定结果（rc=%d）", probe.rc),
				Detail: "可能是参数不支持、权限不足或运行时错误；不能当作“没有变化”",
				Advice: "以 root 手动执行 rpm -Va 核对"}}
		}
		return []Finding{{Module: "完整性", Level: "ok",
			Title:  "rpm -Va 抽查未发现大小/权限/属主变化（45s 限时内完成）",
			Detail: "digest 未校验（控耗时）；全面校验请上机执行 rpm -Va"}}
	}
	var ev []string
	var plainEv []string
	cfg, missing, ghost, plain, other := 0, 0, 0, 0, 0
	for _, l := range lines {
		it := parseRpmVaLine(l)
		switch {
		case it.missing:
			missing++
		case it.marker == "c":
			cfg++
		case it.marker == "g":
			ghost++
		case it.marker == "":
			plain++
		default:
			other++
		}
		decoded := clip(it.label()+" "+it.raw, 240)
		if len(ev) < 10 {
			ev = append(ev, decoded)
		}
		if it.marker == "" && !it.missing && len(plainEv) < 8 {
			plainEv = append(plainEv, decoded)
		}
	}
	var parts []string
	if cfg > 0 {
		parts = append(parts, fmt.Sprintf("配置文件改动 %d", cfg))
	}
	if missing > 0 {
		parts = append(parts, fmt.Sprintf("文件缺失 %d", missing))
	}
	if plain > 0 {
		parts = append(parts, fmt.Sprintf("非配置普通文件 %d", plain))
	}
	if ghost > 0 {
		parts = append(parts, fmt.Sprintf("ghost 文件 %d", ghost))
	}
	if other > 0 {
		parts = append(parts, fmt.Sprintf("其他 %d", other))
	}
	detail := "属性位含义：S=大小 M=权限 U=属主 G=属组 T=时间戳（采集只保留 S/M/U/G 变化，纯时间戳噪音已滤除）；" +
		"行尾 c=配置文件、g=ghost（包记录但不由包安装）。配置文件改动多为人为编辑；" +
		"非配置普通文件（/usr/bin、/usr/lib 等）被改要重点核对；missing=包内文件不在磁盘（升级残留或被人为删除）。"
	fs := []Finding{{Module: "完整性", Level: "warn",
		Title:    fmt.Sprintf("rpm 校验发现 %d 个系统文件与包记录不一致（%s）", len(lines), strings.Join(parts, " / ")),
		Detail:   detail,
		Evidence: ev,
		Advice:   "对照包内文件：rpm -V <包名>；非配置普通文件的改动先留副本再用 dnf reinstall <包名> 恢复，配置改动与运维历史/时间线对齐"}}
	// 非配置的包文件（二进制/库/unit）与包记录不一致 = 被替换/本地篡改的高发信号，
	// 与「配置文件被人工编辑」分开定级（实测报告里两类混在一条里，用户看不出轻重）。
	if plain > 0 {
		fs = append(fs, Finding{Module: "完整性", Level: "danger",
			Title:    fmt.Sprintf("%d 个非配置的包文件（二进制/库/unit）与包记录不一致", plain),
			Detail:   "包内普通文件正常不应变化（升级瞬间除外）；被替换/植入的后门常落在这里",
			Evidence: plainEv,
			Advice:   "rpm -qf 定位包名后 dnf reinstall；来源不明先保留副本再替换，并核对文件时间线与 RECENT 段"})
	}
	return fs
}

// rpmVaAttr 属性位含义（第 1~9 位）：S=大小 M=权限 5=摘要 D=设备 L=链接 U=属主 G=属组 T=时间戳 P=能力。
// 采集侧用 awk 只保留 S/M/U/G 有变化的行（纯时间戳噪音不报），这里仍按位解析以兼容手工样例。
var rpmVaAttrs = []struct {
	pos  int
	flag byte
	desc string
}{
	{0, 'S', "大小"}, {1, 'M', "权限"}, {2, '5', "内容摘要"}, {3, 'D', "设备"},
	{4, 'L', "链接"}, {5, 'U', "属主"}, {6, 'G', "属组"}, {7, 'T', "时间戳"}, {8, 'P', "能力"},
}

// rpmVaItem 一条 rpm -Va 输出。marker：c=配置文件 d=文档 g=ghost（包记录但不由包安装）
// l=许可 r=说明；缺失文件是 `missing 路径` 形态。
type rpmVaItem struct {
	raw     string
	flags   string
	changes []string
	marker  string
	path    string
	missing bool
}

func parseRpmVaLine(l string) rpmVaItem {
	it := rpmVaItem{raw: strings.TrimSpace(l)}
	f := strings.Fields(it.raw)
	if len(f) == 0 {
		return it
	}
	if strings.EqualFold(f[0], "missing") {
		it.missing = true
		it.path = f[len(f)-1]
		return it
	}
	if len(f[0]) >= 8 {
		it.flags = f[0]
		for _, a := range rpmVaAttrs {
			if a.pos < len(it.flags) && it.flags[a.pos] == a.flag {
				it.changes = append(it.changes, a.desc)
			}
		}
	}
	it.path = f[len(f)-1]
	if len(f) >= 3 {
		m := f[len(f)-2]
		if len(m) == 1 && strings.ContainsAny(m, "cdglr") {
			it.marker = m
		}
	}
	return it
}

// label 证据行前缀：先给「这是什么」，再附原始属性串——人不用去记 rpm 的字母含义。
func (it rpmVaItem) label() string {
	if it.missing {
		return "【文件缺失】"
	}
	kind := "普通文件"
	switch it.marker {
	case "c":
		kind = "配置文件"
	case "g":
		kind = "ghost 文件"
	case "d", "l", "r":
		kind = "文档/许可"
	}
	if len(it.changes) == 0 {
		return "【" + kind + "·其他属性变化】"
	}
	return "【" + kind + "·" + strings.Join(it.changes, "/") + "变化】"
}

// matchLines 统计命中任一关键词的行数，并返回前 8 行做证据（每行截断）。
func matchLines(lines []string, kws ...string) (n int, ev []string) {
	for _, l := range lines {
		ll := strings.ToLower(l)
		for _, kw := range kws {
			if strings.Contains(ll, kw) {
				n++
				if len(ev) < 8 {
					ev = append(ev, clip(l, 200))
				}
				break // 一行只计一次，不因多关键词重复计数
			}
		}
	}
	return n, ev
}

// parseLastB 聚合 lastb 输出：一行 = 「用户 终端 来源IP 时间 …」；btmp 结尾的统计行与空行跳过。
func aggregateLastB(out string) (map[string]int, int) {
	byIP := map[string]int{}
	total := 0
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || strings.HasPrefix(l, "btmp begins") {
			continue
		}
		ip := f[2]
		if ip == "" || strings.HasPrefix(ip, ":") && len(ip) < 16 && !strings.Contains(ip, ".") {
			continue // tmux/空终端等占位，不是 IP
		}
		byIP[ip]++
		total++
	}
	return byIP, total
}

// topByCount 按次数取前 n 个来源（降序）。
func topByCount(m map[string]int, n int) []struct {
	IP    string
	Count int
} {
	type kv = struct {
		IP    string
		Count int
	}
	arr := make([]kv, 0, len(m))
	for k, v := range m {
		arr = append(arr, kv{k, v})
	}
	sort.SliceStable(arr, func(i, j int) bool { return arr[i].Count > arr[j].Count })
	if len(arr) > n {
		arr = arr[:n]
	}
	return arr
}

// countAuthLines 从认证日志统计 root 密码成功 / root 密码失败 / 密钥登录。
func countAuthLines(out string) (rootAccepted, rootFailed, pubkey int) {
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.Contains(l, "Accepted password for root"):
			rootAccepted++
		case strings.Contains(l, "Failed password for root"):
			rootFailed++
		case strings.Contains(l, "Accepted publickey"):
			pubkey++
		}
	}
	return
}

// authLines 取含关键词的日志行（证据用）。
func authLines(out, keyword string, max int) []string {
	var es []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, keyword) {
			es = append(es, clip(l, 200))
			if len(es) >= max {
				break
			}
		}
	}
	return es
}

// ---------------- 账户（/etc/passwd 排查） ----------------

// accountFindings 账户维度：uid=0 非 root、重复 uid、空密码、系统账户却可登录、
// 家目录异常（含主机侧算出的 nohome）、可登录普通账户清单、/etc/passwd 修改时间。
//
// 主行格式 name|uid|shell|home（旧报告可能只有 name|uid|shell —— len(p)>=3 天然兼容；
// home 只在存在时才参与家目录判定，避免把旧格式的空 home 误判成异常）。
// 这里**不新增 danger**：已有的 uid=0 与空密码两条 danger 保持不动。
func accountFindings(sec sections) []Finding {
	var fs []Finding
	passwd := sec.Get("ACCOUNTS")
	if strings.TrimSpace(passwd) == "" {
		return []Finding{{Module: "账户", Level: "info",
			Title: "未采集到账户信息", Detail: "本次采集未包含 /etc/passwd 段（ACCOUNTS）"}}
	}
	var uid0 []string
	var loginUsers []string
	var sysLogin []string // 系统账户（0<uid<1000）却配了可登录 shell
	var oddHome []string  // 可登录账户家目录可疑
	uidNames := map[string][]string{}
	mtime, nohome := "", []string{}
	var amtime []string // 关键账户文件的修改时间（shadow/group/gshadow/sudoers）：判断近期是否有变动
	for _, l := range splitLines(passwd) {
		t := strings.TrimSpace(l)
		if s, ok := strings.CutPrefix(t, "mtime:"); ok {
			mtime = strings.TrimSpace(s)
			continue
		}
		if s, ok := strings.CutPrefix(t, "amtime:"); ok {
			amtime = append(amtime, strings.TrimSpace(s))
			continue
		}
		if s, ok := strings.CutPrefix(t, "nohome:"); ok {
			nohome = append(nohome, strings.ReplaceAll(strings.TrimSpace(s), ":", " → "))
			continue
		}
		p := strings.Split(t, "|")
		if len(p) < 3 {
			continue
		}
		name, uidStr, shell := strings.TrimSpace(p[0]), strings.TrimSpace(p[1]), strings.TrimSpace(p[2])
		uid, err := strconv.Atoi(uidStr)
		if err != nil || name == "" {
			continue
		}
		if uid == 0 && name != "root" {
			uid0 = append(uid0, name)
		}
		if isLoginShell(shell) {
			if uid >= 1000 {
				loginUsers = append(loginUsers, name)
			} else if uid > 0 {
				sysLogin = append(sysLogin, name+"（uid "+uidStr+"，"+shell+"）")
			}
			if len(p) >= 4 && isOddHome(strings.TrimSpace(p[3])) {
				oddHome = append(oddHome, name+" → "+strings.TrimSpace(p[3]))
			}
		}
		uidNames[uidStr] = append(uidNames[uidStr], name)
	}

	for _, u := range uid0 {
		fs = append(fs, Finding{Module: "账户", Level: "danger",
			Title:  "账户 " + u + " 拥有 uid=0（root 等价权限，却不在 root 名下）",
			Detail: "后门账户的常见形态：改密码、删账户都管不住它",
			Advice: "确认来源后 userdel -r " + u + "；或改回普通 uid"})
	}
	// 重复 uid：同一 uid 挂在多个账户名下，同样是掩盖身份的常见手法
	var dupUID []string
	for uidStr, names := range uidNames {
		if len(names) > 1 {
			sort.Strings(names)
			dupUID = append(dupUID, "uid "+uidStr+" → "+strings.Join(names, "、"))
		}
	}
	if len(dupUID) > 0 {
		sort.Strings(dupUID)
		fs = append(fs, Finding{Module: "账户", Level: "warn",
			Title:    fmt.Sprintf("%d 组账户共用同一 uid：确认不是刻意隐藏身份", len(dupUID)),
			Detail:   "多个用户名共用同一 uid 时，审计与配额都会认错人；正常运维不会这样建账户",
			Evidence: dupUID,
			Advice:   "核对 /etc/passwd 与来源；不需要的账户 userdel -r 删除"})
	}
	var emptypw []string
	for _, l := range splitLines(sec.Get("SHADOW")) {
		if s, ok := strings.CutPrefix(l, "emptypw:"); ok {
			emptypw = append(emptypw, strings.TrimSpace(s))
		}
	}
	if len(emptypw) > 0 {
		fs = append(fs, Finding{Module: "账户", Level: "danger",
			Title:    fmt.Sprintf("%d 个账户密码为空（任何人都能直接登录）", len(emptypw)),
			Evidence: emptypw,
			Advice:   "passwd <账户> 立即设密码；或 passwd -l <账户> 锁定"})
	}
	if len(sysLogin) > 0 {
		fs = append(fs, Finding{Module: "账户", Level: "warn",
			Title:    fmt.Sprintf("%d 个系统账户配置了可登录 shell（正常应为 nologin）", len(sysLogin)),
			Detail:   "服务账户不需要登录能力；给了 shell 就等于多了一个可交互入口",
			Evidence: sysLogin,
			Advice:   "用 usermod -s /sbin/nologin <账户> 收回登录能力（本平台只建议不代执行）"})
	}
	if len(nohome) > 0 {
		fs = append(fs, Finding{Module: "账户", Level: "warn",
			Title:    fmt.Sprintf("%d 个可登录账户的家目录不存在", len(nohome)),
			Detail:   "配了登录 shell 却没有家目录：登录会落到 /，也可能是手工建的账户漏了 -m",
			Evidence: nohome})
	}
	if len(oddHome) > 0 {
		fs = append(fs, Finding{Module: "账户", Level: "warn",
			Title:    fmt.Sprintf("%d 个可登录账户的家目录落在 / 或临时目录", len(oddHome)),
			Detail:   "临时目录重启即失，是可执行载荷与可疑脚本的常见落点；家目录为 / 则等于没有归属",
			Evidence: oddHome})
	}
	if len(loginUsers) > 0 {
		fs = append(fs, Finding{Module: "账户", Level: "info",
			Title:    fmt.Sprintf("可登录的普通账户 %d 个", len(loginUsers)),
			Evidence: loginUsers})
	}
	if mtime != "" {
		fs = append(fs, Finding{Module: "账户", Level: "info",
			Title:  "账户库（/etc/passwd）最近修改时间： " + mtime,
			Detail: "排查「账户是什么时候被加的」时以此为参照；改密码也会更新该时间"})
	}
	// 关键账户文件的修改时间：用户口径「账户库变动只看修改时间是不是近期，具体是否异常交给 AI 融合分析」
	if len(amtime) > 0 {
		fs = append(fs, Finding{Module: "账户", Level: "info",
			Title:    "账户相关文件修改时间（与本次体检时间对照，判断是否近期有变动）",
			Evidence: amtime})
	}
	if len(fs) == 0 {
		fs = append(fs, Finding{Module: "账户", Level: "ok",
			Title: "账户库未见异常（无 uid=0 额外账户、无重复 uid、无可登录系统账户）"})
	}
	return fs
}

// isOddHome 家目录可疑：为空或 /（无归属），或落在临时目录（重启即失、恶意载荷落点）。
func isOddHome(h string) bool {
	if h == "" || h == "/" {
		return true
	}
	for _, p := range []string{"/tmp", "/var/tmp", "/dev/shm"} {
		if h == p || strings.HasPrefix(h, p+"/") {
			return true
		}
	}
	return false
}

func isLoginShell(shell string) bool {
	switch strings.TrimSpace(shell) {
	case "/bin/bash", "/bin/sh", "/bin/zsh", "/bin/dash", "/bin/ksh",
		"/usr/bin/bash", "/usr/bin/sh", "/usr/bin/zsh", "/usr/bin/dash", "/usr/bin/ksh":
		return true
	}
	return false
}

// ---------------- 持久化（cron / 启动项 / rc.local / ld.so.preload） ----------------

// cronSuspicious 定时任务里出现这些形态就值得人看一眼：下载执行、编码执行、落 /tmp。
var cronSuspicious = []string{"wget ", "curl ", "base64 ", "/tmp/", "/dev/shm", "chmod 777", "python -c", "nc -e", "bash -c"}

func cronFindings(sec sections) []Finding {
	var fs []Finding
	cron := sec.Get("CRON")
	jobs, env := splitCronLines(cron)

	// 可疑形态只在**真实任务行**上扫：环境行（PATH= 里带 /tmp 之类）不算条目更不该告警
	var sus []string
	for _, j := range jobs {
		ll := strings.ToLower(j.text)
		for _, kw := range cronSuspicious {
			if strings.Contains(ll, kw) {
				sus = append(sus, cronLineText(j))
				break
			}
		}
	}
	if len(sus) > 0 {
		fs = append(fs, Finding{Module: "持久化", Level: "warn",
			Title:    fmt.Sprintf("定时任务里有 %d 条包含下载/编码/临时目录的条目：恶意持久化的高发形态", len(sus)),
			Detail:   "内网备份脚本也长这样——逐条核对执行路径，认不准就先注释掉观察",
			Evidence: sus})
	}

	// 概览只数**真实任务行**：环境行（SHELL=/bin/bash 这类）在默认 Rocky 上就有七八行，
	// 全都数进「条目」就是把噪音当结论（实测 9 条里 6 条是 SHELL/PATH/MAILTO）
	var ev []string
	for i, j := range jobs {
		if i == 8 {
			break
		}
		ev = append(ev, cronLineText(j))
	}
	switch {
	case len(jobs) > 0:
		f := Finding{Module: "持久化", Level: "info",
			Title:    fmt.Sprintf("实际定时任务 %d 条", len(jobs)),
			Evidence: ev}
		if len(env) > 0 {
			f.Detail = fmt.Sprintf("另有 %d 行环境配置（SHELL/PATH/MAILTO 等），不计入任务条目", len(env))
		}
		fs = append(fs, f)
	case len(env) > 0:
		fs = append(fs, Finding{Module: "持久化", Level: "info",
			Title:  "未发现实际定时任务（只有环境配置行，没有执行条目）",
			Detail: fmt.Sprintf("环境配置 %d 行：crontab 与 /etc/cron* 均无任务", len(env))})
	default:
		fs = append(fs, Finding{Module: "持久化", Level: "info",
			Title:  "没有采集到任何定时任务条目",
			Detail: "系统当前无 cron 计划；周期脚本若存在，应走 systemd timer（见 UNITS 段）"})
	}
	if rc := sec.Get("RC"); strings.Contains(rc, "ld.so.preload") && strings.Contains(rc, "\n") {
		fs = append(fs, Finding{Module: "持久化", Level: "danger",
			Title:    "/etc/ld.so.preload 存在预加载配置：进程注入型后门的经典落点",
			Evidence: evidence(rc, 5),
			Advice:   "确认内容来源；不明 so 文件先备份再移出，重启后验证"})
	}
	return fs
}

// cronScriptDanger 脚本正文里的高信号形态（比 cron 条目扫描更保守——脚本里 curl/wget 是常态，
// 但「管道直执」「编码解码执行」「/dev/shm 落地」这些基本没有良性场景）。
var cronScriptDanger = []string{"base64 -d", "base64 --decode", "nc -e", "/dev/tcp/"}

// cronScriptPipeRe 管道直执（`| bash` / `|sh` / `| /bin/sh` 等）。单独用正则：
// 子串匹配会把 `| shasum` 也认成 `| sh`，词边界拦住这类误伤。
var cronScriptPipeRe = regexp.MustCompile(`\|\s*(?:[a-z/]+/)?(?:ba|z|da)?sh\b`)

// cronScriptFindings 消费 CRONSCRIPTS 段（定时任务脚本内容采样）。
// 用户口径：「光有路径分析不了脚本是干嘛的」——脚本头部原文以 info 证据入库交 AI 融合判断用途；
// 正文再用高信号词表扫一遍，命中即 warn（确定性底座，AI 挂了也不漏）。
func cronScriptFindings(sec sections) []Finding {
	body := strings.TrimSpace(sec.Get("CRONSCRIPTS"))
	if body == "" {
		return nil
	}
	var files, sus []string
	for _, l := range splitLines(body) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "--- ") {
			files = append(files, strings.TrimSpace(strings.TrimPrefix(t, "--- ")))
			continue
		}
		if t == "" {
			continue
		}
		ll := strings.ToLower(t)
		hit := cronScriptPipeRe.MatchString(ll)
		for _, kw := range cronScriptDanger {
			if strings.Contains(ll, kw) {
				hit = true
				break
			}
		}
		if hit {
			sus = append(sus, t)
		}
	}
	var fs []Finding
	if len(files) > 0 {
		ev := files
		if len(ev) > 12 {
			ev = ev[:12]
		}
		fs = append(fs, Finding{Module: "持久化", Level: "info",
			Title:    fmt.Sprintf("已采样 %d 项定时任务脚本/目录（脚本头部原文入库，供判断用途）", len(files)),
			Detail:   "run-parts 目录给的是清单（含属主/权限/时间）；脚本给的是头部 3KB 原文",
			Evidence: ev})
	}
	if len(sus) > 0 {
		fs = append(fs, Finding{Module: "持久化", Level: "warn",
			Title:    fmt.Sprintf("定时任务脚本正文出现 %d 处编码执行/管道直执形态", len(sus)),
			Detail:   "脚本内容逐行扫描命中；先确认脚本来源与用途（自有脚本先排除自研习惯）",
			Evidence: evidence(strings.Join(sus, "\n"), 8)})
	}
	return fs
}

// ---------------- 网络连接（NETCONN）/ 容器（CONTAINER） ----------------

// estabPeerPort 从 ss established 行取**对端**端口：行内是「本地地址:端口 对端地址:端口」两列，
// 取最后一个地址形态字段；只有一个时就用它。
func estabPeerPort(line string) int {
	last := 0
	for _, f := range strings.Fields(line) {
		i := strings.LastIndex(f, ":")
		if i < 0 {
			continue
		}
		if p, err := strconv.Atoi(f[i+1:]); err == nil && p > 0 && p < 65536 {
			if strings.Contains(f, ".") || strings.Contains(f, "[") {
				last = p
			}
		}
	}
	return last
}

// netConnFindings 消费 NETCONN 段：已建立连接里命中矿池/后门端口 = danger（确定性）；
// 其余连接采样走 info——公网对端是正常运维还是外联 C2 交 AI 融合判断。
func netConnFindings(sec sections) []Finding {
	var n int
	var ev, sus []string
	for _, l := range splitLines(sec.Get("NETCONN")) {
		if !strings.Contains(l, "ESTAB") {
			continue
		}
		n++
		if len(ev) < 8 {
			ev = append(ev, clip(l, 200))
		}
		if p := estabPeerPort(l); susPorts[p] {
			sus = append(sus, clip(l, 200))
		}
	}
	var fs []Finding
	if len(sus) > 0 {
		fs = append(fs, Finding{Module: "网络", Level: "danger",
			Title:    fmt.Sprintf("已建立连接命中 %d 个矿池/后门端口", len(sus)),
			Evidence: sus,
			Advice:   "ss -tnp 找到对应进程，确认不是自己的服务后处置"})
	}
	if n > 0 {
		fs = append(fs, Finding{Module: "网络", Level: "info",
			Title:    fmt.Sprintf("已建立连接采样 %d 条（出站面：供与外联地址、监听、进程交叉分析）", n),
			Evidence: ev})
	}
	return fs
}

// containerFindings 消费 CONTAINER 段：privileged=true 的容器等同宿主 root，是明确的逃逸/提权面。
func containerFindings(sec sections) []Finding {
	body, ok := sec["CONTAINER"]
	body = strings.TrimSpace(body)
	if !ok || body == "" || strings.Contains(body, "docker/podman: unavailable") {
		return nil
	}
	var priv []string
	for _, l := range splitLines(body) {
		if strings.Contains(l, "privileged=true") {
			priv = append(priv, clip(l, 200))
		}
	}
	if len(priv) == 0 {
		return nil
	}
	return []Finding{{Module: "容器", Level: "warn",
		Title:    fmt.Sprintf("存在 %d 个特权容器（privileged=true，等同宿主 root）", len(priv)),
		Detail:   "确认业务是否必需；非必需去掉 --privileged，改用 --cap-add 最小授权",
		Evidence: priv[:min(len(priv), 8)]}}
}

// ---------------- 内核与落盘执行面（KERNEL） ----------------

// kernelFindings 消费 KERNEL 段：tainted 非 0（树外/未签名模块）、core_pattern 管道执行、
// binfmt_misc 解释器注册——内核层被动手脚的确定性信号；mounts/lsmod 进素材交 AI。
func kernelFindings(sec sections) []Finding {
	body := strings.TrimSpace(sec.Get("KERNEL"))
	if body == "" {
		return nil
	}
	var fs []Finding
	for _, l := range splitLines(body) {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "tainted:"):
			v := strings.TrimSpace(strings.TrimPrefix(t, "tainted:"))
			if v != "" && v != "0" && v != "unknown" {
				fs = append(fs, Finding{Module: "内核", Level: "warn",
					Title:  "内核已被树外/未签名模块污染（tainted=" + clip(v, 20) + "）",
					Detail: "专有驱动（加密卡/第三方文件系统）也会置位——对照 lsmod 与宿主是否装过第三方驱动",
					Advice: "逐个 modinfo 核对非发行版模块来源；来源不明的先卸载并排查"})
			}
		case strings.HasPrefix(t, "core_pattern:"):
			v := strings.TrimSpace(strings.TrimPrefix(t, "core_pattern:"))
			// `|/usr/lib/systemd/systemd-coredump ...` 是 systemd 系的默认形态（apport 同理），
			// 不算异常；只有指向**不明管道程序**才告警。
			if strings.HasPrefix(v, "|") && !strings.Contains(v, "systemd-coredump") && !strings.Contains(v, "apport") {
				fs = append(fs, Finding{Module: "内核", Level: "warn",
					Title:  "core dump 管道指向非已知程序（提权面）",
					Detail: "core_pattern = " + clip(v, 120),
					Advice: "确认该程序是己方安装；不明来源先查二进制与来源时间"})
			}
		case strings.HasPrefix(t, "binfmt:"):
			v := strings.TrimSpace(strings.TrimPrefix(t, "binfmt:"))
			if v != "" {
				fs = append(fs, Finding{Module: "内核", Level: "info",
					Title:    "binfmt_misc 有解释器注册（按扩展名执行外部解释器，容器场景常见）",
					Evidence: []string{clip(v, 200)}})
			}
		}
	}
	return fs
}

// autostartFindings 消费 AUTOSTART 段：enabled 但**不属于任何 RPM 包**的 unit（手工/自研常驻服务）
// 逐条列出——这类服务的二进制来源、运行用户、环境变量是供应链与后门分析的关键
// （实测 uploadcd 发布控制台即此类：手工上传二进制 + systemd 常驻 + root 运行）。
func autostartFindings(sec sections) []Finding {
	body := strings.TrimSpace(sec.Get("AUTOSTART"))
	if body == "" {
		return nil
	}
	var units []string
	for _, l := range splitLines(body) {
		if strings.HasPrefix(strings.TrimSpace(l), "unit: ") {
			units = append(units, clip(l, 200))
		}
	}
	if len(units) == 0 {
		return nil
	}
	return []Finding{{Module: "持久化", Level: "info",
		Title:    fmt.Sprintf("有 %d 个 enabled 服务不属于任何 RPM 包（手工/自研常驻，已采样 unit 原文）", len(units)),
		Detail:   "重点看 ExecStart 的二进制来源与时间线、User= 运行身份、Environment= 凭据（值已掩码）、Restart 策略",
		Evidence: units[:min(len(units), 8)]}}
}

// autostartRiskFindings 自启清单里被启发式判为高危的条目（/tmp 落点、|sh、ld.so.preload、
// privileged 容器、可疑 modprobe install…）。
//
// 单独成一条 danger 而不是只在报告抽屉的页签里展示：这类条目决定「重启之后还在不在」，
// 是入侵处置的第一优先级；只挂在页签里，看发现项的人会整体漏掉。
func autostartRiskFindings(sec sections) []Finding {
	var hits []string
	for _, it := range ParseAutostart(sec) {
		if it.Risk != "danger" {
			continue
		}
		line := it.Source + " " + it.Name
		if it.Target != "" && it.Target != it.Name {
			line += " → " + it.Target
		}
		hits = append(hits, clip(line, 200))
	}
	if len(hits) == 0 {
		return nil
	}
	return []Finding{{
		Module: "持久化", Level: "danger",
		Title:    fmt.Sprintf("自启项里有 %d 条高危条目（重启后仍会自动起来）", len(hits)),
		Detail:   "完整清单见报告抽屉「系统自启项」；处置顺序建议：先禁用/删除条目，再清理对应文件与进程",
		Evidence: hits[:min(len(hits), 8)],
	}}
}

// ---------------- 内网信任与登录注入面（TRUST） ----------------
// trustFindings 消费 TRUST 段：hosts.equiv / .rhosts 有内容即 warn（rhosts 式免密信任的经典后门）；
// hosts / ld.so.conf.d / profile.d 进素材交 AI 融合（登录注入与动态库劫持判断）。
func trustFindings(sec sections) []Finding {
	body := strings.TrimSpace(sec.Get("TRUST"))
	if body == "" {
		return nil
	}
	var hits []string
	mark := false
	for _, l := range splitLines(body) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "--- ") {
			mark = strings.Contains(t, "hosts.equiv") || strings.Contains(t, ".rhosts")
			continue
		}
		if mark && t != "" && len(hits) < 8 {
			hits = append(hits, clip(t, 160))
		}
	}
	if len(hits) == 0 {
		return nil
	}
	return []Finding{{Module: "持久化", Level: "warn",
		Title:    "存在 rhosts 式传统免密信任（hosts.equiv / .rhosts 有内容）",
		Detail:   "经典横向移动跳板；现代主机不应存在，多数发行版默认不启用",
		Evidence: hits,
		Advice:   "确认非己方遗留后删除对应文件"}}
}

// ---------------- 时间线对齐（PKG / RECENT / ATJOB） ----------------

// pkgFindings 消费 PKG 段：软件包安装时间线（info）——账户库/配置文件的同秒变更多数能由
// 装包解释（%pre 建系统账户），这是给文件变更找归因的第一手旁证。
func pkgFindings(sec sections) []Finding {
	lines := splitLines(strings.TrimSpace(sec.Get("PKG")))
	if len(lines) == 0 {
		return nil
	}
	ev := lines
	if len(ev) > 8 {
		ev = ev[:8]
	}
	return []Finding{{Module: "完整性", Level: "info",
		Title:    fmt.Sprintf("软件包安装时间线（最近 %d 条采样）", len(lines)),
		Detail:   "与账户库/配置文件修改时间对齐：装包会同时改系统文件与用户组",
		Evidence: ev}}
}

// recentFindings 消费 RECENT 段：近 7 天变更的系统文件。「查过为空」（none）也要明说，
// 不能让「没查」与「查过没变」混在一起（项目既有口径）。
func recentFindings(sec sections) []Finding {
	body, ok := sec["RECENT"]
	if !ok {
		return nil
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return nil
	}
	if body == "none" {
		return []Finding{{Module: "完整性", Level: "ok",
			Title: "近 7 天 /usr/bin、/usr/sbin、/etc 无文件变更"}}
	}
	lines := splitLines(body)
	ev := lines
	if len(ev) > 8 {
		ev = ev[len(ev)-8:] // 采集按时间升序、尾部最新，证据取最新 8 条
	}
	return []Finding{{Module: "完整性", Level: "info",
		Title:    fmt.Sprintf("近 7 天系统目录有 %d 个文件变更（采样，尾部为最新）", len(lines)),
		Detail:   "与 PKG 安装时间线、账户/配置修改时间对齐：区分装包/运维改动与不明来源改动",
		Evidence: ev}}
}

// atFindings 消费 ATJOB 段：at 一次性任务（atq 清单 + at -c 正文尾部）。空队列也出 info。
func atFindings(sec sections) []Finding {
	body, ok := sec["ATJOB"]
	if !ok {
		return nil
	}
	body = strings.TrimSpace(body)
	if body == "" || strings.HasPrefix(body, "atq: unavailable") {
		return nil
	}
	if body == "none" {
		return []Finding{{Module: "持久化", Level: "info",
			Title: "无 at 一次性任务（atq 为空）"}}
	}
	var jobs, sus []string
	for _, l := range splitLines(body) {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "--- ") {
			continue
		}
		if len(jobs) < 8 {
			jobs = append(jobs, clip(t, 160))
		}
		ll := strings.ToLower(t)
		for _, kw := range cronSuspicious {
			if strings.Contains(ll, kw) {
				sus = append(sus, clip(t, 160))
				break
			}
		}
	}
	fs := []Finding{{Module: "持久化", Level: "info",
		Title: "存在 at 一次性任务（已采样 at -c 正文尾部）", Evidence: jobs}}
	if len(sus) > 0 {
		fs = append(fs, Finding{Module: "持久化", Level: "warn",
			Title:    fmt.Sprintf("at 任务正文命中 %d 处下载/编码/临时目录形态", len(sus)),
			Evidence: sus[:min(len(sus), 8)],
			Advice:   "先确认任务来源与用途，不明来源的用 at -d 移除"})
	}
	return fs
}

// cronLine 一条定时任务/环境行，file 记录它出自哪个文件（crontab -l 的输出 file 为空）。
type cronLine struct{ file, text string }

// cronLineText 证据展示用：带上来源文件前缀，用户不用再对行号猜出处。
func cronLineText(cl cronLine) string {
	if cl.file != "" {
		return cl.file + ": " + cl.text
	}
	return cl.text
}

// splitCronLines 把采集的 CRON 段拆成真实任务行与环境行。
// 段内以 `file: 路径` 行标记来源文件，后续行归属最近一个文件。
func splitCronLines(cron string) (jobs, env []cronLine) {
	cur := ""
	for _, l := range splitLines(cron) {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "file: ") {
			cur = strings.TrimSpace(strings.TrimPrefix(t, "file: "))
			continue
		}
		if isCronEnvLine(t) {
			env = append(env, cronLine{cur, t})
			continue
		}
		jobs = append(jobs, cronLine{cur, t})
	}
	return jobs, env
}

// isCronEnvLine 环境行形如 `KEY=value`（键全大写字母/数字/下划线）：SHELL=/bin/bash、MAILTO=root。
// 任务行不可能以裸 KEY= 开头（第一个字段是时间或 @reboot），不会误伤。
func isCronEnvLine(t string) bool {
	i := strings.IndexByte(t, '=')
	if i <= 0 {
		return false
	}
	for _, r := range t[:i] {
		if !(r >= 'A' && r <= 'Z' || r == '_' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// ---------------- 网络 / 进程与文件 ----------------

// susPorts 常见矿池 / 后门端口（v1 内置清单，命中即提示）。
var susPorts = map[int]bool{
	3333: true, 4444: true, 5555: true, 6666: true, 7777: true, 9999: true,
	12345: true, 14444: true, 31337: true, 45700: true,
}

// procEntry 进程索引条目：comm 来自 ps/comm 文件，exe 只在「非标准路径」时才有。
type procEntry struct{ comm, exe, ppid string }

// procIndex 建 pid → (comm, exe) 索引。端口归属、AI 素材都要用它，
// 所以从 procFindings 里抽出来共用，避免两处各解析一遍 PROC 导致口径不一致。
func procIndex(sec sections) map[string]procEntry {
	idx := map[string]procEntry{}
	proc := sec.Get("PROC")
	if strings.TrimSpace(proc) == "" {
		return idx
	}
	inExe := false
	for _, l := range splitLines(proc) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "--- exe") {
			inExe = true
			continue
		}
		if t == "" || strings.HasPrefix(t, "===") {
			continue
		}
		if inExe {
			if i := strings.Index(t, "|"); i > 0 {
				pid, e := t[:i], strings.TrimSpace(t[i+1:])
				en := idx[pid]
				en.exe = e
				idx[pid] = en
			}
			continue
		}
		f := strings.Fields(t)
		if len(f) < 6 {
			continue
		}
		if _, err := strconv.Atoi(f[0]); err != nil {
			continue
		}
		en := idx[f[0]]
		en.comm = f[5]
		en.ppid = f[1]
		idx[f[0]] = en
	}
	return idx
}

// inoOf 从一行 ss 输出里取 ino:NNNN。
func inoOf(l string) string {
	i := strings.Index(l, "ino:")
	if i < 0 {
		return ""
	}
	rest := l[i+4:]
	j := 0
	for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	return rest[:j]
}

// listenRec 一条监听记录（带协议：DNS/NTP 只开 UDP，只采 TCP 会漏）。
type listenRec struct{ proto, port, inode, uid string }

// parsePortmap 解析 PORTMAP 段：监听清单 + inode→pid 反查结果。
func parsePortmap(s string) (listens []listenRec, inodePid map[string]string) {
	inodePid = map[string]string{}
	if strings.TrimSpace(s) == "" {
		return nil, inodePid
	}
	mode := ""
	for _, l := range splitLines(s) {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "--- listen tcp"), strings.HasPrefix(t, "--- listen udp"):
			mode = "listen"
			continue
		case strings.HasPrefix(t, "--- inode -> pid"):
			mode = "map"
			continue
		case strings.HasPrefix(t, "---"):
			mode = ""
			continue
		}
		if t == "" {
			continue
		}
		switch mode {
		case "listen":
			var r listenRec
			for _, f := range strings.Fields(t) {
				switch {
				case strings.HasPrefix(f, "proto="):
					r.proto = strings.TrimPrefix(f, "proto=")
				case strings.HasPrefix(f, "port="):
					r.port = strings.TrimPrefix(f, "port=")
				case strings.HasPrefix(f, "inode="):
					r.inode = strings.TrimPrefix(f, "inode=")
				case strings.HasPrefix(f, "uid="):
					r.uid = strings.TrimPrefix(f, "uid=")
				}
			}
			if r.port != "" && r.inode != "" {
				listens = append(listens, r)
			}
		case "map":
			f := strings.Fields(t)
			if len(f) == 2 {
				inodePid[f[0]] = f[1]
			}
		}
	}
	return listens, inodePid
}

// unitIndex 解析 PROC 段里的 `--- unit ---`：pid → systemd unit。
func unitIndex(sec sections) map[string]string {
	idx := map[string]string{}
	inUnit := false
	for _, l := range splitLines(sec.Get("PROC")) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "--- unit") {
			inUnit = true
			continue
		}
		if strings.HasPrefix(t, "---") {
			inUnit = false
			continue
		}
		if !inUnit || t == "" {
			continue
		}
		f := strings.Fields(t)
		if len(f) == 2 {
			idx[f[0]] = f[1]
		}
	}
	return idx
}

func sortedUniq(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// portOwners 用 PORTMAP 段给监听端口补归属。
//
// ss 拿不到 users 一般就两种原因：进程在别的 netns（容器里）、或权限不足。
// socket inode 全局唯一且不随 netns 变化，所以 /proc/net/tcp 的 inode → /proc/<pid>/fd 反查
// 能定位到 pid，再配合 PROC 段的 comm/exe 得到进程名。
//
// 注意这里**不用 ss -e 的 ino 字段**：实测它与 fd 里的 socket 编号对不上（同一进程两次跑出不同值），
// /proc/net/tcp 的 inode 才是与 fd 一致的那个。
func portOwners(portmap string, idx map[string]procEntry) []string {
	listens, inodePid := parsePortmap(portmap)
	if len(listens) == 0 || len(inodePid) == 0 {
		return nil
	}
	var out []string
	for _, li := range listens {
		pid, ok := inodePid[li.inode]
		if !ok {
			continue // 反查不到：容器 netns 里的进程、或采集瞬间已退出
		}
		p := idx[pid]
		who := strings.TrimSpace(p.comm + " " + p.exe)
		if who == "" {
			who = "（进程名未采集到）"
		}
		out = append(out, fmt.Sprintf("port %s（uid %s，inode %s）→ pid %s %s", li.port, li.uid, li.inode, pid, who))
	}
	return out
}

// serviceFindings 服务 ↔ 端口映射。
//
// 用户口径（重要）：内网服务器没有出口/安全组放通的话，就算有监听端口也访问不到，
// 所以**按端口罗列风险价值很低**；真正要的是「哪个服务开了哪些端口」。
// 同时后门的典型形态是「不留端口」——所以还要把「常驻但不在任何 unit 下、且不监听」的进程挑出来。
func serviceFindings(sec sections) []Finding {
	listens, inodePid := parsePortmap(sec.Get("PORTMAP"))
	if len(listens) == 0 {
		return nil
	}
	procs := procIndex(sec)
	units := unitIndex(sec)

	byPid := map[string]map[string]bool{}
	for _, l := range listens {
		pid, ok := inodePid[l.inode]
		if !ok {
			continue
		}
		if byPid[pid] == nil {
			byPid[pid] = map[string]bool{}
		}
		byPid[pid][l.port+"/"+l.proto] = true
	}

	var fs []Finding
	byUnit := map[string]map[string]bool{}
	var noUnit []string
	for pid, ports := range byPid {
		if u := units[pid]; u != "" {
			if byUnit[u] == nil {
				byUnit[u] = map[string]bool{}
			}
			for p := range ports {
				byUnit[u][p] = true
			}
			continue
		}
		noUnit = append(noUnit, fmt.Sprintf("pid %s %s（无 unit）→ %s",
			pid, strings.TrimSpace(procs[pid].comm), strings.Join(sortedUniq(ports), ", ")))
	}

	unitNames := make([]string, 0, len(byUnit))
	for u := range byUnit {
		unitNames = append(unitNames, u)
	}
	sort.Strings(unitNames)
	sort.Strings(noUnit)

	ev := make([]string, 0, len(unitNames)+len(noUnit))
	for _, u := range unitNames {
		ev = append(ev, u+" → "+strings.Join(sortedUniq(byUnit[u]), ", "))
	}
	ev = append(ev, noUnit...)
	if len(ev) > 0 {
		fs = append(fs, Finding{Module: "网络", Level: "info",
			Title:    fmt.Sprintf("服务端口映射：%d 个 unit、%d 个无 unit 进程在监听", len(unitNames), len(noUnit)),
			Detail:   "按「谁开了哪些端口」组织。端口能否被访问取决于出口与防火墙，这里不做风险定级",
			Evidence: evidence(strings.Join(ev, "\n"), 40)})
	}

	// 后门形态：ppid=1（已被 init 收养）、不属于任何 unit、不监听任何端口。
	// 这类东西在端口表里永远看不到，只能从进程侧发现 —— 正是用户说的「后门一般不留端口」。
	var daemons []string
	for pid, e := range procs {
		if units[pid] != "" || len(byPid[pid]) > 0 || e.ppid != "1" {
			continue
		}
		if e.comm == "" || strings.HasPrefix(e.comm, "[") {
			continue // 内核线程
		}
		who := strings.TrimSpace(e.comm + " " + e.exe)
		daemons = append(daemons, fmt.Sprintf("pid %s %s", pid, who))
	}
	sort.Strings(daemons)
	if len(daemons) > 0 {
		fs = append(fs, Finding{Module: "进程与文件", Level: "info",
			Title:    fmt.Sprintf("%d 个进程常驻但不在任何 systemd unit 下，且没有监听端口", len(daemons)),
			Detail:   "后门常不留端口（靠反连/被动通信），这类进程只能从进程侧核对来源；也可能是手工 nohup 起的业务程序",
			Evidence: evidence(strings.Join(daemons, "\n"), 20),
			Advice:   "逐个确认：rpm -qf <exe> 有输出=包管理安装；无输出=手工投放，核对变更记录与启动方式"})
	}
	return fs
}

func netFindings(sec sections) []Finding {
	var fs []Finding
	net := sec.Get("NET")
	var pub []string
	var sus []string
	for _, l := range splitLines(net) {
		if !strings.Contains(l, "LISTEN") && !strings.Contains(l, "UNCONN") {
			continue
		}
		pub = append(pub, clip(l, 160))
		if port := listenPort(l); susPorts[port] {
			sus = append(sus, clip(l, 160))
		}
	}
	if len(sus) > 0 {
		fs = append(fs, Finding{Module: "网络", Level: "danger",
			Title:    fmt.Sprintf("监听端口命中 %d 个常见矿池/后门端口", len(sus)),
			Evidence: sus,
			Advice:   "ss -tunlp 找到对应进程，确认不是自己的服务后处置"})
	}
	if len(pub) > 0 {
		fs = append(fs, Finding{Module: "网络", Level: "info",
			Title:    fmt.Sprintf("对外监听 %d 项（v1 仅展示；基线对比在后续版本）", len(pub)),
			Evidence: pub})
	}
	// 端口归属补全：ss 没有 users 的，用 inode 反查补上 pid/进程名
	if owners := portOwners(sec.Get("PORTMAP"), procIndex(sec)); len(owners) > 0 {
		fs = append(fs, Finding{Module: "网络", Level: "info",
			Title:    fmt.Sprintf("%d 个「无进程归属」的监听端口已定位到进程", len(owners)),
			Detail:   "ss 看不到进程通常是容器 netns 或权限不足；这里按 socket inode 反查 /proc/<pid>/fd 得到",
			Evidence: owners})
	}
	return fs
}

// listenPort 从 ss 输出行抓本地端口：*port 形如 0.0.0.0:22 / [::]:22 / 10.0.0.1:8080。
func listenPort(line string) int {
	for _, f := range strings.Fields(line) {
		if i := strings.LastIndex(f, ":"); i >= 0 {
			if p, err := strconv.Atoi(f[i+1:]); err == nil && p > 0 && p < 65536 {
				// 只认地址形态（含点或 [::）：避免把进程名里的数字当端口
				if strings.Contains(f, ".") || strings.Contains(f, "[") {
					return p
				}
			}
		}
	}
	return 0
}

// minerNames 常见挖矿程序名（前缀匹配）。
var minerNames = []string{"kdevtmpfsi", "kinsing", "xmrig", "minerd", "minergate", "cryptonight"}

// systemComms 系统进程名：comm 命中它、但可执行文件不在系统目录 = 伪装进程。
// 后门最省事的一招就是把进程名改成 sshd / kworker，肉眼 ps 一眼看不出。
var systemComms = map[string]bool{
	"sshd": true, "sshd:": true, "systemd": true, "crond": true, "cron": true,
	"kworker": true, "kswapd0": true, "kthreadd": true, "dbus-daemon": true,
	"NetworkManager": true, "auditd": true, "rsyslogd": true, "polkitd": true,
	"agetty": true, "login": true, "sudo": true, "su": true, "systemd-journal": true,
	"systemd-logind": true, "systemd-udevd": true,
}

// isSystemPath 可执行文件是否落在发行版管理的目录里（rpm 包的文件都在这几处）。
func isSystemPath(p string) bool {
	for _, pre := range []string{"/usr/bin/", "/usr/sbin/", "/usr/lib/", "/usr/lib64/",
		"/usr/libexec/", "/usr/local/bin/", "/usr/local/sbin/", "/bin/", "/sbin/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// procFindings 后门进程判定。
//
// 依据是 /proc/<pid>/exe 给出的**真实二进制路径**，不是 ps 的 args[0] ——
// 进程能随手改写自己的 argv，只有 exe 链接指向真正在跑的文件。
// 四类信号按危险度递减：已删除的二进制 > 临时目录里的 > 伪装系统名 > 非标准路径。
func procFindings(sec sections) []Finding {
	var fs []Finding
	proc := sec.Get("PROC")
	if strings.TrimSpace(proc) == "" {
		// 连段都没有：要么是老版本采集端，要么采集整段失败。
		// 同样不能当作「没有可疑进程」，明确标无法判定。
		return []Finding{{Module: "进程与文件", Level: "info",
			Title:  "进程清单未采集到：后门判定无法进行",
			Detail: "本次采集没有返回 PROC 段，无法核对进程与二进制归属",
			Advice: "确认主机装有 procps-ng 后重新体检"}}
	}

	type pinfo struct{ comm, args string }
	procs := map[string]pinfo{}
	var exePid, exePath []string
	inExe := false
	total := 0
	for _, l := range splitLines(proc) {
		t := strings.TrimSpace(l)
		// 采集端标题是 “--- exe (非标准路径 / 已删除) ---”，精确匹配旧串会让整段判定失效。
		if strings.HasPrefix(t, "--- exe") {
			inExe = true
			continue
		}
		if t == "" || strings.HasPrefix(t, "===") {
			continue
		}
		if inExe {
			if i := strings.Index(t, "|"); i > 0 {
				exePid = append(exePid, t[:i])
				exePath = append(exePath, strings.TrimSpace(t[i+1:]))
			}
			continue
		}
		f := strings.Fields(t)
		if len(f) < 6 {
			continue
		}
		if _, err := strconv.Atoi(f[0]); err != nil {
			continue // 表头或杂行
		}
		total++
		args := ""
		if len(f) > 6 {
			args = strings.Join(f[6:], " ")
		}
		procs[f[0]] = pinfo{comm: f[5], args: args}
	}

	var deleted, inTmp, faked, odd []string
	for i, pid := range exePid {
		p := exePath[i]
		low := strings.ToLower(p)
		comm := ""
		if info, ok := procs[pid]; ok {
			comm = info.comm
		}
		line := fmt.Sprintf("pid %s %s → %s", pid, comm, clip(p, 160))
		switch {
		case strings.Contains(low, "(deleted)"):
			deleted = append(deleted, line)
		case strings.HasPrefix(low, "/tmp/") || strings.HasPrefix(low, "/dev/shm/") || strings.HasPrefix(low, "/var/tmp/"):
			inTmp = append(inTmp, line)
		case systemComms[comm] && !isSystemPath(low):
			faked = append(faked, line)
		case !isSystemPath(low) && !strings.HasPrefix(low, "/opt/") && !strings.HasPrefix(low, "/usr/local/"):
			odd = append(odd, line)
		}
	}

	if len(deleted) > 0 {
		fs = append(fs, Finding{Module: "进程与文件", Level: "danger",
			Title: fmt.Sprintf("%d 个进程的二进制已被删除但仍在运行", len(deleted)),
			Detail: "典型手法：替换或删除磁盘上的文件后进程继续跑，肉眼查文件看不出问题；" +
				"取证前先别重启（重启即失联）",
			Evidence: evidence(strings.Join(deleted, "\n"), 10),
			Advice:   "对每个 pid 执行：ls -l /proc/<pid>/exe 确认；cp /proc/<pid>/exe /root/backup-<pid> 留证后，再 kill 并排查持久化"})
	}
	if len(inTmp) > 0 {
		fs = append(fs, Finding{Module: "进程与文件", Level: "danger",
			Title:    fmt.Sprintf("%d 个进程从临时目录运行", len(inTmp)),
			Detail:   "正常服务不会把可执行文件放在 /tmp、/dev/shm、/var/tmp；内存盘上的重启即消失",
			Evidence: evidence(strings.Join(inTmp, "\n"), 10),
			Advice:   "先留证（cp /proc/<pid>/exe /root/）再 kill；随后查 crontab 与 systemd unit 里的拉起来源"})
	}
	if len(faked) > 0 {
		fs = append(fs, Finding{Module: "进程与文件", Level: "danger",
			Title:    fmt.Sprintf("%d 个进程伪装成系统进程名", len(faked)),
			Detail:   "进程名是 sshd/kworker 这类系统名，但真实二进制不在 /usr 下 —— 用 ps 看名字会被骗过去",
			Evidence: evidence(strings.Join(faked, "\n"), 10),
			Advice:   "核对二进制来源：rpm -qf <exe>；不属于任何包即为异常，留证后终止并排查启动项"})
	}
	if len(odd) > 0 {
		fs = append(fs, Finding{Module: "进程与文件", Level: "warn",
			Title:    fmt.Sprintf("%d 个进程从非标准路径运行", len(odd)),
			Detail:   "可能是自研或解压部署的业务程序，也可能是落地后门；用包归属确认（rpm -qf）",
			Evidence: evidence(strings.Join(odd, "\n"), 10),
			Advice:   "逐个确认来源：rpm -qf <exe> 有输出=包管理安装；无输出=人工/脚本投放，核对变更记录"})
	}

	// 已知挖矿/后门程序名（args 里出现即命中，与路径判定互补）
	var sus []string
	for _, info := range procs {
		ll := strings.ToLower(info.comm + " " + info.args)
		for _, m := range minerNames {
			if strings.Contains(ll, m) {
				sus = append(sus, clip(info.comm+" "+info.args, 160))
				break
			}
		}
	}
	if len(sus) > 0 {
		fs = append(fs, Finding{Module: "进程与文件", Level: "danger",
			Title:    fmt.Sprintf("%d 个进程命中已知挖矿/后门程序名", len(sus)),
			Evidence: evidence(strings.Join(sus, "\n"), 10),
			Advice:   "先 kill 进程、再清持久化（crontab / systemd unit），否则会复活"})
	}

	if len(fs) == 0 {
		if total == 0 {
			// 老版本采集端给的是 `ps aux` 格式（列数不同，解析不到），但对「已知挖矿程序名」
			// 仍能逐行命中 —— 历史报告重新分析时不能把这个能力丢掉。
			var legacy []string
			for _, l := range splitLines(proc) {
				ll := strings.ToLower(l)
				for _, m := range minerNames {
					if strings.Contains(ll, m) {
						legacy = append(legacy, clip(l, 160))
						break
					}
				}
			}
			if len(legacy) > 0 {
				fs = append(fs, Finding{Module: "进程与文件", Level: "danger",
					Title:    fmt.Sprintf("进程清单命中 %d 个已知挖矿/后门程序名", len(legacy)),
					Evidence: legacy,
					Advice:   "先 kill 进程、再清持久化（crontab / systemd unit），否则会复活"})
				return fs
			}
			// 采不到进程 ≠ 没有可疑进程。必须明说「无法判定」，
			// 否则一份「未发现」的 ok 结论会让人以为后门面已经排除了。
			fs = append(fs, Finding{Module: "进程与文件", Level: "info",
				Title:  "进程清单未采集到：后门判定无法进行",
				Detail: "主机上 ps 不可用或输出被截断（极简镜像常见），本次没有可分析的进程数据",
				Advice: "确认主机装有 procps-ng（dnf install -y procps-ng）后重新体检"})
			return fs
		}
		fs = append(fs, Finding{Module: "进程与文件", Level: "ok",
			Title:  fmt.Sprintf("进程清单 %d 个，未发现可疑二进制归属", total),
			Detail: "已核对每个进程 /proc/<pid>/exe 的真实路径：无临时目录、无已删除、无伪装系统名"})
	}
	return fs
}

func tmpFindings(sec sections) []Finding {
	tmp := sec.Get("TMP")
	if strings.TrimSpace(tmp) == "" {
		return nil
	}
	lv := "warn"
	if strings.Contains(tmp, "/dev/shm") {
		lv = "danger" // 内存盘上的可执行文件重启即消失，是恶意载荷的首选落点
	}
	fs := []Finding{{Module: "进程与文件", Level: lv,
		Title:    fmt.Sprintf("临时目录里有 %d 个可执行文件", countNonEmpty(tmp)),
		Detail:   "正常业务不会把可执行文件放 /tmp；/dev/shm 里的会随重启消失，取证前别重启",
		Evidence: evidence(tmp, 10)}}
	return fs
}

// ---------------- 提权（wheel/sudo 组 + sudoers 授权） ----------------

// sudoAdminGroups 标准管理组：Rocky/RHEL 用 wheel，Debian 系用 sudo，admin 兼容。
var sudoAdminGroups = []string{"wheel", "sudo", "admin"}

// privFindings 提权维度：谁能 sudo 到 root、有没有免密授权（NOPASSWD）、有没有意外授权。
//
// 两条「不虚报」的底线：
//  1. Rocky 出厂 /etc/sudoers 里 `%wheel ALL=(ALL) ALL` 是**未注释的默认配置**，把它判成
//     告警会让每台 Rocky 常驻一条噪点 → 标准主体（wheel/sudo/admin/root）的 (ALL) 只作
//     info 陈述；warn 只留给标准主体之外的额外授权；danger 只给 NOPASSWD。
//  2. sudoers 是 0440，只有 root 凭据可读。采不到必须说「采不到」，不能因为「没看见授权」
//     就断言「没有提权路径」——所以 collect-as 行是判定前提。
func privFindings(sec sections) []Finding {
	const module = "提权"
	priv := sec.Get("PRIV")
	if strings.TrimSpace(priv) == "" {
		return []Finding{{Module: module, Level: "info",
			Title:  "未采集提权信息",
			Detail: "本次采集未包含提权段（PRIV），无法判断 sudo 授权情况"}}
	}

	collectAs := ""
	var groupEvidence, members, nopasswd, unexpected, sudoersLines []string
	sudoersRead := false
	curFile := ""
	for _, l := range splitLines(priv) {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		switch {
		case strings.HasPrefix(t, "collect-as:"):
			collectAs = strings.TrimSpace(strings.TrimPrefix(t, "collect-as:"))
		case strings.HasPrefix(t, "group: "):
			groupEvidence = append(groupEvidence, clip(t, 200))
			if _, ms := parseGroupLine(t); len(ms) > 0 {
				for _, m := range ms {
					if m != "root" && !containsStr(members, m) {
						members = append(members, m)
					}
				}
			}
		case strings.HasPrefix(t, "file: "):
			curFile = strings.TrimSpace(strings.TrimPrefix(t, "file: "))
			if curFile == "/etc/sudoers" {
				sudoersRead = true
			}
		default:
			if curFile == "" {
				continue
			}
			line := clip(curFile+": "+t, 200)
			sudoersLines = append(sudoersLines, line)
			if strings.Contains(t, "NOPASSWD") {
				nopasswd = append(nopasswd, line)
			} else if isUnexpectedSudoGrant(t) {
				unexpected = append(unexpected, line)
			}
		}
	}

	var fs []Finding
	if len(nopasswd) > 0 {
		fs = append(fs, Finding{Module: module, Level: "danger",
			Title:    fmt.Sprintf("sudoers 有 %d 条免密提权授权（NOPASSWD）：无需密码即可取得 root", len(nopasswd)),
			Detail:   "NOPASSWD 把「拿到该账户」直接等于「拿到 root」——爆破或密钥泄露的后果被成倍放大",
			Evidence: nopasswd,
			Advice:   "确认确有必要；否则去掉 NOPASSWD，或把授权收窄到具体命令而非 ALL"})
	}
	if len(unexpected) > 0 {
		fs = append(fs, Finding{Module: module, Level: "warn",
			Title:    fmt.Sprintf("sudoers 有 %d 条标准主体之外的提权授权：确认是己方有意配置", len(unexpected)),
			Detail:   "标准管理组（" + strings.Join(sudoAdminGroups, "/") + "）与 root 之外的授权多为后期临时添加，最容易变成被遗忘的提权口子",
			Evidence: unexpected,
			Advice:   "逐条核对；不再需要的授权用 visudo 从其所在文件移除"})
	}
	if len(members) > 0 {
		fs = append(fs, Finding{Module: module, Level: "info",
			Title:    fmt.Sprintf("可 sudo 提权的账户 %d 个（管理组成员）", len(members)),
			Detail:   "来源：" + strings.Join(sudoAdminGroups, "/") + " 组",
			Evidence: groupEvidence})
	}
	if !sudoersRead {
		fs = append(fs, Finding{Module: module, Level: "info",
			Title:  "读不到 /etc/sudoers：提权授权无法完整判定",
			Detail: "采集身份 " + nonEmpty(collectAs, "未知") + "。sudoers 是 0440，只有 root 凭据可读；管理组成员已可用，但 sudoers 里的额外授权与 NOPASSWD 看不见",
			Advice: "用 root 凭据重新采集；或在主机上逐账户执行 sudo -l 核对"})
	}
	if len(fs) == 0 {
		fs = append(fs, Finding{Module: module, Level: "ok",
			Title:  "除 root 外未发现额外提权路径",
			Detail: fmt.Sprintf("管理组无成员、sudoers 共 %d 条规则且无额外授权", len(sudoersLines))})
	}
	return fs
}

// parseGroupLine 解析采集侧「group: wheel -> a,b」行，返回组名与成员。
func parseGroupLine(line string) (name string, members []string) {
	body := strings.TrimSpace(strings.TrimPrefix(line, "group: "))
	name, list, ok := strings.Cut(body, "->")
	if !ok {
		return "", nil
	}
	name = strings.TrimSpace(name)
	for _, m := range strings.Split(list, ",") {
		if m = strings.TrimSpace(m); m != "" {
			members = append(members, m)
		}
	}
	return name, members
}

// isUnexpectedSudoGrant 判断一条 sudoers 规则是否属于「标准主体之外」的提权授权。
// 只看带 ALL= 的规则行（Defaults / Cmnd_Alias 等不是提权路径）。
func isUnexpectedSudoGrant(rule string) bool {
	if !strings.Contains(rule, "ALL=") {
		return false
	}
	f := strings.Fields(rule)
	if len(f) == 0 {
		return false
	}
	s := strings.ToLower(strings.TrimLeft(f[0], "%+")) // %组 / +netgroup
	if s == "root" {
		return false
	}
	return !containsStr(sudoAdminGroups, s)
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ---------------- 命令审计覆盖度（历史共享 / auditd 命令执行审计） ----------------

// histSharingFile 一个 rc 文件的共享配置解析结果。
type histSharingFile struct {
	path       string
	lines      []string // 命中的配置行（证据，不含 file 前缀）
	histappend bool     // shopt -s histappend：退出时追加而非截断
	push       bool     // history -a：把当前会话新命令追加回文件
	pull       bool     // history -r：重读文件里其他会话的新命令
	zsh        bool     // SHARE_HISTORY / INC_APPEND_HISTORY
}

// share 共享程度：full（历史文件持续且完整）/ partial（配置不完整）/ ""（未开启）。
//
// 判定的是**文件完整性**（审计读的就是历史文件），不是「并发会话能不能互相看见」：
//   - zsh：SHARE_HISTORY / INC_APPEND_HISTORY；
//   - histappend + history -a：退出时追加 + 每个提示符把新命令写回文件 → 文件持续完整
//     （实测 /etc/bashrc 的常见形态；`history -r` 只影响会话之间能否互相看见，不影响文件完整性）；
//   - history -a + history -r：内存表与文件同步，退出时的覆盖也不会丢记录。
//
// 缺 histappend 只 push：会话退出时 bash 用内存表覆盖文件，其他会话追加的记录会被抹掉 → partial。
func (f histSharingFile) share() string {
	if f.zsh || (f.histappend && f.push) || (f.push && f.pull) {
		return "full"
	}
	if f.push || f.pull || f.histappend {
		return "partial"
	}
	return ""
}

// evidence 该文件的命中行（带来源文件前缀）。
func (f histSharingFile) evidence() []string {
	es := make([]string, 0, len(f.lines))
	for _, l := range f.lines {
		es = append(es, clip(f.path+": "+l, 200))
	}
	return es
}

// parseHistSharing 解析 HISTSHR 段：按 `file:` 归拢每个配置文件的共享相关命中行。
func parseHistSharing(shr string) []histSharingFile {
	var out []histSharingFile
	var cur *histSharingFile
	for _, l := range splitLines(shr) {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "file: ") {
			if cur != nil {
				out = append(out, *cur)
			}
			cur = &histSharingFile{path: strings.TrimSpace(strings.TrimPrefix(t, "file: "))}
			continue
		}
		if cur == nil {
			continue
		}
		// grep -n 输出形如 `80:    shopt -s histappend`；剥掉行号后若是注释行则忽略——
		// 把注释掉的共享配置当成「已开启」会给出虚假的留存保证（运维常把配置注释掉）。
		content := t
		if i := strings.IndexByte(t, ':'); i >= 0 {
			content = t[i+1:]
		}
		if strings.HasPrefix(strings.TrimSpace(content), "#") {
			continue
		}
		ll := strings.ToLower(t)
		hit := false
		if strings.Contains(ll, "histappend") {
			cur.histappend, hit = true, true
		}
		if strings.Contains(ll, "history -a") {
			cur.push, hit = true, true
		}
		if strings.Contains(ll, "history -r") {
			cur.pull, hit = true, true
		}
		if strings.Contains(ll, "share_history") || strings.Contains(ll, "inc_append_history") {
			cur.zsh, hit = true, true
		}
		if hit {
			cur.lines = append(cur.lines, t)
		}
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return out
}

// isSystemRCPath 系统级 rc 路径（对所有账户生效）。
func isSystemRCPath(p string) bool { return strings.HasPrefix(p, "/etc/") }

// histSharingFindings 判定「并发 SSH 会话的命令历史是否共享」。
//
// 动机（用户实测）：bash 只在会话退出时把历史写入 .bash_history，**不同 SSH 会话之间默认不共享**——
// A 会话敲的命令 B 会话看不到，未退出的长会话更是完全不在文件里。RHEL/Rocky 的 /etc/bashrc 出厂
// 给交互式 shell 设 `PROMPT_COMMAND="history -a; history -c; history -r"`，于是每个提示符都把新命令
// 追加回文件并重读，实现「准实时 + 跨会话」。所以采到 .bash_history 后必须先确认共享是否开启，
// 否则「历史干净」根本不足以支撑结论。
//
// 判定是**配置启发式**：只看配置文件，不执行登录 shell 读 effective shopt（那会 source 主机自己的
// rc，属额外副作用面，违背只读口径）。因此允许「无法判定」态，且**永不出 danger**。
func histSharingFindings(sec sections) []Finding {
	const module = "审计设施"
	files := parseHistSharing(sec.Get("HISTSHR"))
	if len(files) == 0 {
		return []Finding{{Module: module, Level: "info",
			Title:  "无法判定历史共享（配置不可读或未采集）",
			Detail: "只看配置文件做启发式判断，未执行登录 shell 验证；配置文件不可读时无法判定"}}
	}
	var sysEv, userEv, partialEv []string
	for _, f := range files {
		switch f.share() {
		case "full":
			if isSystemRCPath(f.path) {
				sysEv = append(sysEv, f.evidence()...)
			} else {
				userEv = append(userEv, f.evidence()...)
			}
		case "partial":
			partialEv = append(partialEv, f.evidence()...)
		}
	}
	switch {
	case len(sysEv) > 0:
		return []Finding{{Module: module, Level: "ok",
			Title:    "历史共享已开启：命令会实时写入历史文件",
			Detail:   "系统级配置命中（histappend + history -a，或 history -a 与 -r，或 zsh SHARE_HISTORY）。histappend 保证退出时是追加而非覆盖，记录不会丢；history -a 需由 PROMPT_COMMAND 在每个提示符触发，才会把新命令持续写回文件（只在退出时落盘的实时性差一些）。判定为配置启发式，未执行登录 shell 验证；history -r 只决定并发会话能否互相看见，不影响文件完整性",
			Evidence: sysEv}}
	case len(userEv) > 0:
		return []Finding{{Module: module, Level: "warn",
			Title:    "仅部分账户开启历史共享：其余账户的并发会话命令不会互见",
			Detail:   "系统级未开启，只有个别用户在自己的 rc 里配置了共享；这些账户之外的历史不可信",
			Evidence: userEv,
			Advice:   "在 /etc/bashrc 统一加 shopt -s histappend 与 PROMPT_COMMAND=\"history -a; history -c; history -r; $PROMPT_COMMAND\"（本平台只建议不代执行）"}}
	case len(partialEv) > 0:
		return []Finding{{Module: module, Level: "warn",
			Title:    "历史共享配置不完整：历史文件可能被会话退出时的覆盖截断",
			Detail:   "只命中 histappend / history -a / history -r 中的一部分。缺 shopt -s histappend 时，会话退出会用内存表覆盖文件，抹掉其他会话追加的记录；缺 history -a 时只有退出才落盘，未退出的会话命令不在文件里",
			Evidence: partialEv,
			Advice:   "补全为：shopt -s histappend；PROMPT_COMMAND=\"history -a; history -c; history -r; $PROMPT_COMMAND\"（本平台只建议不代执行）"}}
	default:
		return []Finding{{Module: module, Level: "warn",
			Title:  "未开启历史共享：并发 SSH 会话与实时命令不会落盘，命令历史不完整",
			Detail: "bash 默认只在会话退出时写入历史，多会话各自为政；即用户实测的「不通 ssh 连接不共享 history」",
			Advice: "在 /etc/bashrc 加 shopt -s histappend 与 PROMPT_COMMAND 的 history -a/-r；或启用 auditd 命令审计（execve 规则）"}}
	}
}

// cmdAuditHasExecve CMDAUDIT 段是否表明 auditd 在审计命令执行。
func cmdAuditHasExecve(out string) bool {
	return strings.TrimSpace(out) != "" &&
		!strings.Contains(out, "auditctl: unavailable") &&
		strings.Contains(out, "execve")
}

// cmdAuditFindings 判定 auditd 是否在审计**命令执行**（execve）。
//
// 这是命令留痕最可靠的来源：execve 规则把「谁在什么会话里执行了什么」落进 audit 日志，
// 不受会话是否共享历史、是否 unset HISTFILE、是否 HISTCONTROL=ignorespace 影响。
// 没有它，history 就是唯一线索，而 history 天然残缺（见 histSharingFindings）。
func cmdAuditFindings(sec sections) []Finding {
	const module = "审计设施"
	out := sec.Get("CMDAUDIT")
	if strings.TrimSpace(out) == "" {
		return []Finding{{Module: module, Level: "info",
			Title:  "无法判定命令执行审计（未采集到 auditd 规则）",
			Detail: "本次采集未包含 CMDAUDIT 段"}}
	}
	if strings.Contains(out, "auditctl: unavailable") {
		return []Finding{{Module: module, Level: "info",
			Title:  "auditd 未安装：命令执行审计不可用",
			Detail: "auditd 的安装与运行状态见上面的 auditd 判定；未安装时命令无法通过 audit 留痕"}}
	}
	var rules, execve []string
	for _, l := range splitLines(out) {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "auditctl:") || strings.HasPrefix(t, "No rules") {
			continue
		}
		rules = append(rules, clip(t, 200))
		if strings.Contains(t, "execve") {
			execve = append(execve, clip(t, 200))
		}
	}
	switch {
	case len(execve) > 0:
		return []Finding{{Module: module, Level: "ok",
			Title:    fmt.Sprintf("auditd 已配置命令执行审计（%d 条 execve 规则）", len(execve)),
			Detail:   "SSH 会话内执行的命令会落到 audit 日志，不受会话历史是否共享影响",
			Evidence: execve}}
	case len(rules) > 0:
		return []Finding{{Module: module, Level: "warn",
			Title:    "auditd 有规则但未审计命令执行（无 execve）",
			Detail:   "现有规则覆盖文件/登录等，命令本身不留痕，多会话命令无法追溯",
			Evidence: rules[:min(len(rules), 6)],
			Advice:   "增加命令执行审计（示例，仅给命令不代执行）：auditctl -a always,exit -F arch=b64 -S execve -k cmd，并写入 /etc/audit/rules.d/ 持久化"}}
	default:
		return []Finding{{Module: module, Level: "info",
			Title:  "auditd 规则清单为空（auditctl -l 无输出）",
			Detail: "可能是以非 root 身份采集，或规则被清空"}}
	}
}

// historyCovered 命令留痕覆盖度：历史共享已开启，或 auditd 已审计 execve。
// 两者皆无时采集到的 history 必然残缺，结论只能是 info，不能给 ok。
func historyCovered(sec sections) bool {
	for _, f := range parseHistSharing(sec.Get("HISTSHR")) {
		if f.share() == "full" {
			return true
		}
	}
	return cmdAuditHasExecve(sec.Get("CMDAUDIT"))
}

// ---------------- 命令历史（.bash_history / .zsh_history） ----------------

// histLine 历史文件中的一行，file 记录来源文件（空表示无来源标记）。
type histLine struct{ file, text string }

// splitFileLines 按 `file: 路径` 分段（沿用 CRON/KEYS 的来源标记模式），
// 但**不做任何环境行启发式**——`HISTSIZE=0`、`HISTFILE=/dev/null` 这类行正是要抓的
// 反取证标记，若用 splitCronLines 的 isCronEnvLine 会把它们当环境行丢掉。
func splitFileLines(s string) []histLine {
	var out []histLine
	cur := ""
	for _, l := range splitLines(s) {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "file: ") {
			cur = strings.TrimSpace(strings.TrimPrefix(t, "file: "))
			continue
		}
		out = append(out, histLine{cur, t})
	}
	return out
}

// histDangerKeywords 反取证与提权落点：命中即 danger。
// 不依赖 `history -c`——它在写盘前就清了内存表，几乎不会出现在文件里；可靠的标记是
// 「让历史不再写盘」的那几个（unset HISTFILE / HISTFILE=/dev/null / HISTSIZE=0 / set +o history）。
var histDangerKeywords = []string{
	"unset histfile", "histfile=/dev/null", "histsize=0", "histfilesize=0",
	"set +o history", "/dev/null ~/.bash_history", "history -c",
	"usermod -o -u 0", "useradd", "authorized_keys", "ld.so.preload",
}

// histWarnKeywords 恶意操作的高发形态：**不含 /tmp/**（管理员日常操作噪声太大）。
// 管道喂 shell（curl … | bash）不走关键词表，见 pipeToShell——纯子串匹配会把 `ls | shuf` 误伤。
var histWarnKeywords = []string{
	"base64 -d", "base64 --decode", "nc -e", "ncat -e", "socat", "/dev/shm",
	"chmod 777", "python -c",
}

// pipeToShell 判断命令是否把输出直接喂给 shell 解释执行（curl … | bash 这类）。
// 要求管道目标是一个**完整的 shell 名**（后面是空白或行尾）：否则 `ls | shuf` 会被
// `| sh` 前缀误伤——这是实测最容易踩的假阳性。
func pipeToShell(line string) bool {
	for _, sh := range []string{"bash", "sh", "zsh", "dash", "ksh"} {
		for _, sep := range []string{"|" + sh, "| " + sh} {
			i := strings.Index(line, sep)
			if i < 0 {
				continue
			}
			j := i + len(sep)
			if j < len(line) {
				c := line[j]
				if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' {
					continue // 形如 `| shuf`：不是 shell
				}
			}
			return true
		}
	}
	return false
}

// redact 敏感信息脱敏：历史命令里常有明文口令（mysql -pXXX、--password=、TOKEN=…、URL 内嵌凭据）。
// 证据会入库 SQLite 并整包发给 AI，必须先掩掉——对齐既有「不回传 shadow 哈希 / 不回传完整公钥」的边界。
var (
	rePwFlag   = regexp.MustCompile(`(--password[= ]\s*|(?:^|\s)-p)\S+`)
	reSecretKV = regexp.MustCompile(`(?i)(token|secret|passwd|password|api[_-]?key|access[_-]?key)\s*[=:]\s*\S+`)
	reURLCred  = regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`)
)

func redact(s string) string {
	s = rePwFlag.ReplaceAllString(s, "$1******")
	s = reSecretKV.ReplaceAllString(s, "$1=******")
	s = reURLCred.ReplaceAllString(s, "://******@")
	return s
}

// histHit 是否命中任一关键词（大小写不敏感，调用方已转小写）。
func histHit(lowerLine string, kws []string) bool {
	for _, kw := range kws {
		if strings.Contains(lowerLine, kw) {
			return true
		}
	}
	return false
}

// histEvidence 生成一条可展示的证据：脱敏（历史常见明文口令）后截断。
func histEvidence(l histLine) string {
	t := redact(l.text)
	if l.file != "" {
		t = l.file + ": " + t
	}
	return clip(t, 200)
}

// historyLimits 命令历史的固有局限说明（用户实测「不通 ssh 连接不共享 history」的成因）。
func historyLimits(ts int) string {
	s := "局限：bash 只在会话退出时写入历史，未退出的会话没有记录；history -c 清掉的命令不会落盘；HISTCONTROL=ignorespace 会让空格开头的命令不留痕；这只读文件不覆盖实时审计。"
	if ts > 0 {
		return s + fmt.Sprintf("含 %d 条时间戳（#epoch）可对齐时间线。", ts)
	}
	return s + "无时间戳行（未开 HISTTIMEFORMAT），无法对齐时间线。"
}

// historyFindings 命令历史维度：扫可疑命令，并**按覆盖度决定结论强度**。
func historyFindings(sec sections) []Finding {
	const module = "命令历史"
	out := sec.Get("HISTORY")
	if strings.TrimSpace(out) == "" {
		return []Finding{{Module: module, Level: "info",
			Title:  "未采集到 shell 命令历史",
			Detail: "没有可读的 .bash_history / .zsh_history（需 root 凭据；或用户关闭了历史记录）"}}
	}
	lines := splitFileLines(out)
	if len(lines) == 0 {
		return []Finding{{Module: module, Level: "info",
			Title:  "命令历史文件为空",
			Detail: "历史通常只在会话退出时写入——当前登录会话未退出，或历史被关闭，都会是空文件"}}
	}

	var danger, warn []string
	ts, content := 0, 0
	for _, l := range lines {
		if strings.HasPrefix(l.text, "#") {
			if _, err := strconv.Atoi(strings.TrimPrefix(l.text, "#")); err == nil {
				ts++ // HISTTIMEFORMAT 开启时，bash 以 #<epoch> 行记录时间戳
				continue
			}
		}
		content++
		ll := strings.ToLower(l.text)
		switch {
		case histHit(ll, histDangerKeywords):
			danger = append(danger, histEvidence(l))
		case histHit(ll, histWarnKeywords) || histHit(ll, minerNames) || pipeToShell(ll):
			warn = append(warn, histEvidence(l))
		}
	}

	const maxEv = 8
	if len(danger) > 0 {
		return []Finding{{Module: module, Level: "danger",
			Title:    fmt.Sprintf("命令历史命中 %d 条反取证/提权命令", len(danger)),
			Detail:   "关历史、清历史、改 uid 0、写 authorized_keys/ld.so.preload 是入侵后掩盖痕迹的典型动作；也可能是己方运维，须逐条核对。 " + historyLimits(ts),
			Evidence: danger[:min(len(danger), maxEv)],
			Advice:   "对每条命令定位执行账户与时间；确认异常后按入侵处置（清持久化再阻断）"}}
	}
	if len(warn) > 0 {
		return []Finding{{Module: module, Level: "warn",
			Title:    fmt.Sprintf("命令历史命中 %d 条可疑命令", len(warn)),
			Detail:   "下载执行、编码解码、反弹 shell、写内存盘等形态；内网运维脚本也常长这样，逐条核对执行者。 " + historyLimits(ts),
			Evidence: warn[:min(len(warn), maxEv)],
			Advice:   "核对来源与用途；陌生来源的命令按入侵处置"}}
	}

	// 采到历史且无命中：结论强度取决于覆盖度——证据不全时不能给 ok
	if !historyCovered(sec) {
		return []Finding{{Module: module, Level: "info",
			Title:  fmt.Sprintf("已采集 %d 行历史，未发现可疑命令（覆盖不完整，结论仅供参考）", content),
			Detail: "未开启会话共享且没有 auditd 命令审计：并发会话与未退出会话的命令不在历史里，采到的只是部分。 " + historyLimits(ts)}}
	}
	return []Finding{{Module: module, Level: "ok",
		Title:  fmt.Sprintf("已采集 %d 行历史，未发现可疑命令", content),
		Detail: historyLimits(ts)}}
}

// ---------------- 小工具 ----------------

func splitLines(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func countNonEmpty(s string) int {
	n := 0
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	return n
}

func containsLine(s, sub string) bool {
	for _, l := range splitLines(s) {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// sectionHasActive 判断 systemctl is-active 输出里是否有「真的在运行」的行。
// 必须整行精确匹配：子串匹配会把 `inactive` 里的 `active` 也算进去
// （实测踩到：rsyslog 没跑却被判成在运行，数据源缺失的提醒反而消失）。
func sectionHasActive(s string) bool {
	for _, l := range splitLines(s) {
		if strings.TrimSpace(l) == "active" {
			return true
		}
	}
	return false
}

// supportedIDs RHEL 系发行版白名单。
//
// 判定标准不是「名字像 Rocky」，而是**体系一致**：dnf + rpm + systemd + utmp 日志。
// 采集脚本本身没有任何发行版分支（全部 command -v 探测 + 兜底），规则层也只用
// `dnf install` 一种包管理器建议，所以这几家的产物口径是同一个。
//
// 用户环境补 Alibaba Cloud Linux 3（ID=alinux，RHEL 8 系，dnf/rpm 齐备）。
var supportedIDs = map[string]bool{
	"rocky":     true,
	"almalinux": true,
	"centos":    true,
	"rhel":      true,
	"ol":        true, // Oracle Linux
	"alinux":    true, // Alibaba Cloud Linux 3（Soaring Falcon）
	"anolis":    true, // 龙蜥（同为 RHEL 兼容系）
}

// Supported 支持范围：RHEL 兼容系 7 及以上。其余主机扫描时直接标「不支持」，
// 不出半真半假的报告 —— Debian 系的包管理/日志/提权面全都不同，硬分析只会误导。
func Supported(osID, osRaw string) bool {
	rel := parseOSRelease(osRaw)
	id := strings.ToLower(strings.TrimSpace(osID))
	if id == "" {
		id = rel.ID
	}
	if !supportedIDs[id] {
		// 衍生版兜底：ID 认不出来，但原始 OS 串里带 RHEL 血缘的也放行
		l := strings.ToLower(osRaw)
		if !strings.Contains(l, "rhel") && !strings.Contains(l, "centos") && !strings.Contains(l, "rocky") {
			return false
		}
	}
	// 版本下限：RHEL/CentOS 6 没有 systemd 与新版工具，采出来也是半份报告。
	// Alibaba Cloud Linux 3 的 VERSION_ID=3、Anolis 23 的 VERSION_ID=23 不是 RHEL 大版本，不参与比较。
	floorID := id
	if !supportedIDs[floorID] {
		floorID = rel.ID // 衍生版兜底时按 OS 段里的真实 ID 判版本
	}
	switch floorID {
	case "rhel", "centos", "ol", "rocky", "almalinux":
		if m := rel.major(); m > 0 && m < 7 {
			return false
		}
	}
	return true
}
