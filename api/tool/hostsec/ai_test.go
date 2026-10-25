// ai_test.go 融合层的纯函数测试（素材装配 / 新规则），喂样例即可，不发任何 IO。
package hostsec

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestFuseMaterial 融合素材装配：段按优先级取、单段与总量封顶、缺段自然跳过、空素材给兜底说明。
func TestFuseMaterial(t *testing.T) {
	sec := sections{
		"OS":       "rocky|Rocky",
		"ACCOUNTS": "root|0|/bin/bash|/root\namtime:/etc/sudoers 2026-10-16 09:00:00",
		"NET":      "tcp LISTEN 0 128 0.0.0.0:22 users:((\"sshd\",pid=1,user=root))",
	}
	out := fuseMaterial(sec)
	if !strings.Contains(out, "### 账户库") || !strings.Contains(out, "### 监听端口") {
		t.Fatalf("素材缺段: %s", out)
	}
	if strings.Contains(out, "### 发行版") {
		t.Fatal("未在 fuseOrder 的段不应出现（OS 是判定用，不进素材）")
	}
	if !strings.Contains(out, "sshd") {
		t.Fatal("端口段原文应保留（启动进程与属主是关联分析的原料）")
	}
	// 单段截断（素材现在前面固定有「采集覆盖」，不能再用总长度卡段上限）
	big := strings.Repeat("x", fuseSectionCap+100)
	out = fuseMaterial(sections{"ACCOUNTS": big})
	if strings.Count(out, "x") > fuseSectionCap || !strings.Contains(out, "（本段截断）") {
		t.Fatalf("超长段应截断: x=%d len=%d", strings.Count(out, "x"), len(out))
	}
	// 总量封顶：按优先级取，超限后低优先级段整体放弃
	sec2 := sections{}
	for _, it := range []string{"ACCOUNTS", "PRIV", "HISTORY", "NET", "WTMP", "BTMP", "AUTHLOG"} {
		sec2[it] = strings.Repeat("y", 12<<10)
	}
	out = fuseMaterial(sec2)
	if len(out) > fuseTotalCap+64 {
		t.Fatalf("素材总量应封顶: len=%d", len(out))
	}
	if !strings.Contains(out, "### 账户库") {
		t.Fatal("高优先级段必须在场")
	}
	// 空 / 无落库文本：兜底说明而非空字符串
	if !strings.Contains(fuseMaterial(nil), "暂无落库采集文本") {
		t.Fatal("空素材要兜底说明")
	}
	if !strings.Contains(fuseMaterial(sections{"OS": "rocky|Rocky"}), "暂无落库采集文本") {
		t.Fatal("只有非素材段时也要兜底说明")
	}
}

// TestCoverageText 覆盖说明必须把“采集身份 / 缺失段 / 判定边界”带到 AI 面前，
// 否则“没采到”会被模型写成“没问题”。
func TestCoverageText(t *testing.T) {
	sec := sections{
		"OS":       "centos|7|platform:el7|CentOS Linux 7 (Core)",
		"COLLECT":  "user: ops\nuid: 1000",
		"ACCOUNTS": "root|0|/bin/bash|/root",
		"PROC":     "1 0 root Ss 100 systemd /usr/lib/systemd/systemd",
	}
	out := coverageText(sec)
	for _, want := range []string{"非 root", "uid=1000", "el7", "未采集/为空", "无法判定"} {
		if !strings.Contains(out, want) {
			t.Fatalf("覆盖说明缺少 %q:\n%s", want, out)
		}
	}
	// 素材必须把覆盖说明放在最前面
	mat := fuseMaterial(sec)
	if !strings.HasPrefix(mat, "### 采集覆盖") {
		t.Fatalf("覆盖说明应在素材最前:\n%.120s", mat)
	}
}

// TestFailedFindings 失败服务判定：段缺失静默跳过（老采集端）、0=ok、1-2=warn、≥3=danger。
func TestFailedFindings(t *testing.T) {
	if fs := failedFindings(sections{}); len(fs) != 0 {
		t.Fatalf("段缺失应跳过: %+v", fs)
	}
	okF := failedFindings(sections{"FAILED": "0 loaded units listed."})
	if len(okF) != 1 || okF[0].Level != "ok" {
		t.Fatalf("0 个失败应 ok: %+v", okF)
	}
	one := "  UNIT LOAD ACTIVE SUB DESCRIPTION\n  nginx.service loaded failed failed nginx\n\n1 loaded units listed."
	warnF := failedFindings(sections{"FAILED": one})
	if len(warnF) != 1 || warnF[0].Level != "warn" || !strings.Contains(warnF[0].Title, "1 个服务") {
		t.Fatalf("1 个失败应 warn: %+v", warnF)
	}
	three := "  a.service loaded failed failed A\n  b.service loaded failed failed B\n  c.service loaded failed failed C\n3 loaded units listed."
	dangerF := failedFindings(sections{"FAILED": three})
	if len(dangerF) != 1 || dangerF[0].Level != "danger" || len(dangerF[0].Evidence) != 3 {
		t.Fatalf("≥3 个失败应 danger 且带证据: %+v", dangerF)
	}
}

// TestNewSectionsFindings 新增采集面（SSH/SELinux/防火墙/文件提权/登录防护/加固/完整性）：
// 鲜明危险判 warn/danger、正常判 ok 自证、段缺失静默跳过（不动既有夹具报告）。
func TestNewSectionsFindings(t *testing.T) {
	// —— SSH（Rocky 9/10 用 sshd -T 生效值）
	sshBad := sections{"SSH": "permitrootlogin yes\npermitemptypasswords yes\npasswordauthentication yes\nx11forwarding yes\n"}
	fs := sshFindings(sshBad)
	levels := map[string]string{}
	for _, f := range fs {
		levels[f.Title] = f.Level
	}
	if levels["SSH 允许 root 直接登录（PermitRootLogin yes）"] != "warn" {
		t.Fatalf("root 直登应 warn: %+v", fs)
	}
	foundDanger := false
	for _, f := range fs {
		if strings.Contains(f.Title, "空密码登录") && f.Level == "danger" {
			foundDanger = true
		}
	}
	if !foundDanger {
		t.Fatalf("空密码登录应 danger: %+v", fs)
	}
	sshOK := sshFindings(sections{"SSH": "permitrootlogin prohibit-password\npasswordauthentication no\n"})
	if len(sshOK) != 1 || sshOK[0].Level != "ok" {
		t.Fatalf("无危险项应 ok 自证: %+v", sshOK)
	}
	if fs := sshFindings(sections{}); len(fs) != 0 {
		t.Fatalf("SSH 段缺失应跳过: %+v", fs)
	}

	// —— SELinux：Enforcing=ok / Permissive=warn / Disabled=danger
	if fs := selinuxFindings(sections{"SELINUX": "Enforcing\nSELINUX=enforcing"}); fs[0].Level != "ok" {
		t.Fatalf("Enforcing 应 ok: %+v", fs)
	}
	if fs := selinuxFindings(sections{"SELINUX": "Permissive\nSELINUX=permissive"}); fs[0].Level != "warn" {
		t.Fatalf("Permissive 应 warn: %+v", fs)
	}
	if fs := selinuxFindings(sections{"SELINUX": "Disabled\nSELINUX=disabled"}); fs[0].Level != "danger" {
		t.Fatalf("Disabled 应 danger: %+v", fs)
	}
	if fs := selinuxFindings(sections{}); len(fs) != 0 {
		t.Fatalf("SELINUX 段缺失应跳过: %+v", fs)
	}

	// —— 防火墙：running=ok / not running=warn / nft 兜底=info
	if fs := firewallFindings(sections{"FIREWALL": "active\nenabled\nstate: running"}); fs[0].Level != "ok" {
		t.Fatalf("运行中应 ok: %+v", fs)
	}
	if fs := firewallFindings(sections{"FIREWALL": "inactive\ndisabled\nstate: not running"}); fs[0].Level != "warn" {
		t.Fatalf("未运行应 warn: %+v", fs)
	}
	if fs := firewallFindings(sections{"FIREWALL": "backend: nftables\nchain INPUT {...}"}); fs[0].Level != "info" {
		t.Fatalf("nft 兜底应 info: %+v", fs)
	}

	// —— 文件提权面：caps/异常文件非空 → warn；SUID 计数 → info
	fsp := fsprivFindings(sections{"FSPRIV": "--- SUID/SGID ---\n/usr/bin/sudo\n--- capabilities ---\n/usr/bin/ping cap_net_raw=ep\n--- /etc world-writable / 无属主 ---\n/etc/foo\n"})
	if len(fsp) != 3 || fsp[0].Level != "info" || fsp[1].Level != "warn" || fsp[2].Level != "warn" {
		t.Fatalf("文件提权面判定不对: %+v", fsp)
	}

	// —— 登录防护：有 faillock=ok；缺=info
	if fs := pamFindings(sections{"PAM": "auth required pam_faillock.so"}); fs[0].Level != "ok" {
		t.Fatalf("有 faillock 应 ok: %+v", fs)
	}
	if fs := pamFindings(sections{"PAM": "file: /etc/pam.d/system-auth\nauth sufficient pam_unix.so"}); fs[0].Level != "info" {
		t.Fatalf("缺 faillock 应 info: %+v", fs)
	}

	// —— 内核加固：ASLR 非 2 warn / LEGACY warn / 正常 ok
	hd := hardenFindings(sections{"HARDEN": "kernel.randomize_va_space = 0\nnet.ipv4.tcp_syncookies = 0\ncrypto-policies: LEGACY\n"})
	if len(hd) != 3 {
		t.Fatalf("加固偏离项应 3 条: %+v", hd)
	}
	for _, f := range hd {
		if f.Level != "warn" {
			t.Fatalf("偏离项应 warn: %+v", f)
		}
	}
	if fs := hardenFindings(sections{"HARDEN": "kernel.randomize_va_space = 2\ncrypto-policies: DEFAULT\n"}); fs[0].Level != "ok" {
		t.Fatalf("正常加固应 ok: %+v", fs)
	}

	// —— 完整性：空=ok（限时完成）、有变化=warn 带证据
	if fs := integrityFindings(sections{"INTEGRITY": ""}); fs[0].Level != "ok" {
		t.Fatalf("无变化应 ok: %+v", fs)
	}
	if fs := integrityFindings(sections{"INTEGRITY": "S.5....T.  c /etc/foo\nSM5....T.  /usr/bin/bar"}); fs[0].Level != "warn" || len(fs[0].Evidence) != 2 {
		t.Fatalf("有变化应 warn 带证据: %+v", fs)
	}

	// —— 段缺失批量静默：BuildFindings 对空段不产这些模块项
	for _, f := range BuildFindings(sections{}, "rocky") {
		for _, m := range []string{"SSH", "防火墙", "SELinux", "文件提权面", "登录防护", "内核加固", "完整性"} {
			if f.Module == m {
				t.Fatalf("空采集不应产出 %s：%+v", m, f)
			}
		}
	}
}

// TestAccountMetaAndWho 账户文件修改时间（amtime）与在线会话（WHO）：
// 段有就出信息项、没有就静默跳过（保持既有夹具的报告结构不变）。
func TestAccountMetaAndWho(t *testing.T) {
	base := sections{"ACCOUNTS": "root|0|/bin/bash|/root\nmtime:2026-10-01 10:00:00 +0800"}
	for _, f := range accountFindings(base) {
		if strings.Contains(f.Title, "账户相关文件修改时间") {
			t.Fatal("无 amtime 行不应产出该信息项")
		}
	}
	withMeta := sections{"ACCOUNTS": "root|0|/bin/bash|/root\nmtime:2026-10-01 10:00:00 +0800\namtime:/etc/sudoers 2026-10-16 09:00:00 +0800"}
	found := false
	for _, f := range accountFindings(withMeta) {
		if strings.Contains(f.Title, "账户相关文件修改时间") && len(f.Evidence) == 1 {
			found = true
		}
	}
	if !found {
		t.Fatal("有 amtime 行应产出修改时间信息项（用户口径：账户变动先看文件修改时间）")
	}

	// WHO：缺失→不产出；空→明确「没有在线会话」；有→列证据
	for _, f := range loginFindings(sections{}) {
		if strings.Contains(f.Title, "在线") {
			t.Fatal("WHO 段缺失不应产出在线会话项")
		}
	}
	out := ""
	for _, f := range loginFindings(sections{"WHO": ""}) {
		out += f.Title
	}
	if !strings.Contains(out, "没有在线用户会话") {
		t.Fatalf("空 WHO 应明确说没有会话: %s", out)
	}
	out = ""
	for _, f := range loginFindings(sections{"WHO": "root pts/0 2026-10-16 10:00 (10.1.1.1)"}) {
		out += f.Title + strings.Join(f.Evidence, " ")
	}
	if !strings.Contains(out, "当前在线会话") || !strings.Contains(out, "10.1.1.1") {
		t.Fatalf("WHO 有内容应列证据: %s", out)
	}
}

// TestClampNote 补充说明归一化：空 → 占位；超长按字符截断（不能把中文切成半个字）。
func TestClampNote(t *testing.T) {
	if got := clampNote("   \n\t "); got != "（未提供）" {
		t.Fatalf("空白应转为占位，实际 %q", got)
	}
	if got := clampNote("  仅安全组内可达  "); got != "仅安全组内可达" {
		t.Fatalf("应 trim 首尾空白，实际 %q", got)
	}
	long := strings.Repeat("端口只对安全组开放。", 400) // 10 字 × 400 = 4000 字，超上限
	got := clampNote(long)
	r := []rune(got)
	if len(r) > noteCap+8 {
		t.Fatalf("截断后长度 %d，超出上限", len(r))
	}
	if !strings.HasSuffix(got, "（已截断）") {
		t.Fatalf("截断后应有标记，实际结尾 %q", got[len(got)-12:])
	}
	if !utf8.ValidString(got) {
		t.Fatal("按字节截断把中文切坏了")
	}
}

// TestBuildUserMessageNote 补充说明必须真的落进 C 段，且为空时给占位而不是留空。
func TestBuildUserMessageNote(t *testing.T) {
	note := "这是阿里云 ECS，安全组只放通 22/443，22 限公司出口 IP"
	msg := buildUserMessage("web-01", "10.0.0.5", "Rocky 9.4", "2026-10-20 10:00:00", "2026-10-20 10:00:00",
		"[]", "（素材）", note)
	if !strings.Contains(msg, "## C. 使用者补充的背景") {
		t.Fatal("用户提示词缺少 C 段")
	}
	if !strings.Contains(msg, note) {
		t.Fatal("补充说明没有进入提示词")
	}
	// 空输入走占位：模型看到「（未提供）」比看到空行更不会误以为被截断
	empty := buildUserMessage("h", "1.1.1.1", "os", "-", "-", "[]", "-", clampNote(""))
	if !strings.Contains(empty, "（未提供）") {
		t.Fatal("空补充说明应给占位")
	}
}

// TestSystemPromptMentionsNote system prompt 必须写明「补充说明只用于修正判定」，
// 否则模型要么忽略它、要么拿它编造采集里没有的事实。
func TestSystemPromptMentionsNote(t *testing.T) {
	if !strings.Contains(hostsecAISystem, "使用者补充") {
		t.Fatal("system prompt 未说明补充说明的处理规则")
	}
	if !strings.Contains(hostsecAISystem, "下调风险") {
		t.Fatal("system prompt 未说明「据此下调风险」这一核心用法")
	}
}

// TestAggregateFindings 跨机聚合：多数主机共有 = 基线，个别主机独有 = 差异（优先排查）。
// 「3 个进程」与「5 个进程」必须归一到同一项（计数型数字不该把同类问题拆开）。
func TestAggregateFindings(t *testing.T) {
	hosts := []fusionHost{
		{Name: "web-01", Findings: []Finding{
			{Module: "审计设施", Level: "warn", Title: "auditd 未运行"},
			{Module: "进程与文件", Level: "danger", Title: "3 个进程从临时目录运行"},
			{Module: "加固", Level: "ok", Title: "内核参数正常"},
		}},
		{Name: "web-02", Findings: []Finding{
			{Module: "审计设施", Level: "warn", Title: "auditd 未运行"},
			{Module: "进程与文件", Level: "danger", Title: "5 个进程从临时目录运行"},
		}},
		{Name: "web-03", Tag: "k8s-worker", Coverage: "非 root 采集（结论不可当正常）；缺失/为空: 失败登录",
			Findings: []Finding{
				{Module: "审计设施", Level: "warn", Title: "auditd 未运行"},
				{Module: "提权", Level: "danger", Title: "sudoers 有 2 条免密提权授权",
					Evidence: []string{"NOPASSWD: ALL（/etc/sudoers.d/ops）"}},
			}},
	}
	agg := aggregateFindings(hosts)

	if len(agg.Rare) != 1 {
		t.Fatalf("差异项应为 1 条（sudoers），实际 %d：%+v", len(agg.Rare), agg.Rare)
	}
	if !strings.Contains(agg.Rare[0].Title, "sudoers") || len(agg.Rare[0].Hosts) != 1 || agg.Rare[0].Hosts[0] != "web-03" {
		t.Fatalf("差异项不对：%+v", agg.Rare[0])
	}

	// 基线项：auditd 3/3、临时目录进程 2/3（3个/5个被归一）
	var auditdN, tmpN int
	for _, it := range agg.Common {
		if strings.Contains(it.Title, "auditd") {
			auditdN = len(it.Hosts)
		}
		if strings.Contains(it.Title, "临时目录") {
			tmpN = len(it.Hosts)
		}
	}
	if auditdN != 3 {
		t.Fatalf("auditd 应覆盖 3 台，实际 %d：%+v", auditdN, agg.Common)
	}
	if tmpN != 2 {
		t.Fatalf("「N 个进程」应合并为 2 台，实际 %d（归一化失效？）：%+v", tmpN, agg.Common)
	}
	// ok 级不参与聚合
	for _, it := range append(agg.Rare, agg.Common...) {
		if it.Level == "ok" {
			t.Fatalf("ok 不该进聚合：%+v", it)
		}
	}

	// 提示词里要出现差异段与基线段，且列出主机名
	msgs := buildFusionMessages(hosts, "这是阿里云环境，安全组只放通 22/443")
	if len(msgs) != 2 || msgs[0].Role != "system" {
		t.Fatalf("消息结构不对：%+v", msgs)
	}
	body := msgs[1].Content
	for _, want := range []string{
		"集群范围（3 台）", "采集覆盖", "k8s-worker", "非 root 采集",
		"跨机差异", "基线项", "sudoers", "NOPASSWD: ALL", "web-03",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("提示词缺少 %q：\n%s", want, body)
		}
	}
	if !strings.Contains(body, "阿里云环境") {
		t.Fatalf("补充背景没带进提示词：\n%s", body)
	}
}
