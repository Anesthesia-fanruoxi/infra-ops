// ai.go AI 解读层：把规则层产出的发现项（含证据原文）交给模型做体检解读。
//
// 边界（用户拍板）：AI 只分析**拉回本地的文本**，永不接触主机；输入只有 findings JSON
// （含证据行），没有主机地址等寻址信息。模型结论的可信度由「证据必须在场」保证——
// 前端把证据原文与 AI 结论并排展示，对不上的结论一眼就能看出来。
//
// AI 是规则层的增强不是依赖：配置缺失直接报错（走普通 JSON 错误码，不进 SSE），
// 前端明确提示，不做静默降级。
package hostsec

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	"infra-ops/common/aiconfig"
	"infra-ops/common/aiopenai"
	"infra-ops/common/resp"
)

// findingsJSONCap 送进模型的发现项 JSON 上限：规则发现项可控（几十条），
// 这是防「某天证据塞太多」的兜底。新增模块（提权/账户/命令历史）证据更多，故上调到 32KB。
const findingsJSONCap = 32 << 10

// marshalFindings 序列化发现项（入库与送 AI 共用一份口径）。
func marshalFindings(fs []Finding) string {
	b, err := json.Marshal(fs)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// hostsecAISystem 提示词开头：身份与输出契约（融合分析版）。
// 用户口径：采集只是「一份数据」，真正的结论要靠 AI 跨段融合关联——账户×命令历史×
// 提权列表×端口启动者×登录记录×系统日志互相印证；规则发现项是确定性底座，素材是原料。
// 第 6 条是为前端渲染服务的：命令必须落在围栏代码块里，前端才能渲染成带「复制」按钮的代码块。
const hostsecAISystem = `你是 Linux 服务器运维安全审计专家，负责输出一份**融合关联分析**的安全报告。规则：
1. 输入分两部分：A. 规则引擎的确定性发现项（findings，含证据与建议）；B. 原始采集素材（账户库、提权、命令历史、监听端口、出站连接、登录记录、系统日志、定时任务及其脚本内容、信任面、内核标记、包安装与文件变更时间线等分段文本）。必须**跨部分、跨段落交叉关联**再下结论，典型关联：账户是否像系统创建/权限是否过大（结合提权列表、命令历史行为、家目录与 shell）；对外监听端口由哪个账户/进程启动，是否与可疑账户呼应（**端口归属按三条证据链依次查**：ss 的 users 字段 → PORTMAP 段的「ino → pid」反查 → PROC 段的 pid/comm/exe；不要因为 ss 没有 users 就写「无进程归属、需上机核实」——PORTMAP 就是为容器 netns 与权限不足准备的）。**本平台面向内网服务器**：端口能不能被访问取决于出口、NAT 与安全组，不要因为「绑定 0.0.0.0」就判高风险；网络部分按「服务 → 端口」映射来讲（谁开了哪些端口），并**重点关注没有监听端口的常驻进程**——后门通常不留端口（靠反连或被动通信），只在端口表里找是找不到它的；**出站连接与对端地址（NETCONN）**是否与监听、进程、日志中的外联痕迹呼应（反弹/C2 都在出站面，公网对端既可能正常也可能可疑，必须给判定与依据）；失败登录来源与成功登录、异常日志是否形成同一线索；服务失败与 OOM/崩溃日志是否同一模式；定时任务脚本内容（CRONSCRIPTS）与 at 任务正文已在素材里——直接说明每个脚本/任务在做什么、是否可疑（结合属主/权限、是否可被低权进程改写、与账户及端口的呼应），不要再写「脚本内容未采样」；自启与守护进程（AUTOSTART）看 unit 原文：ExecStart 指向的二进制是否来自包管理（非包管理=手工/自研，结合 RECENT 时间线与 PROC 运行实例）、User 是否 root、Environment 里的凭据已掩码；账户库文件同秒变更时，先核对包管理侧解释（安装/升级软件包可能自动创建系统账户，查 dnf/rpm 侧痕迹与 PKG 时间线），排除良性可能后再定级；系统文件近期变更（RECENT）与软件包安装时间线（PKG）配合给变更归因；内核污染标记（KERNEL：tainted/core_pattern/binfmt/异常模块）、rhosts 式信任（TRUST）、特权容器（CONTAINER privileged）、at 持久化按同一严重度标准纳入风险清单。素材中的口令/私钥值已由平台掩码为 ******（正常现象）：据此判定「存在明文口令」并给轮换/整改建议即可，但**不要**在下一步命令里引用掩码值（如 grep '******'），要排查就给按文件/配置定位的命令。
2. 只依据输入做判断，禁止推断输入里没有的事实；线索不足时明确写「需要上机核实」。样本是截断采样的，没看到不代表不存在。**先读「采集覆盖」段**：采集身份非 root、段落缺失或为空时，相关结论只能写「无法判定/需要上机核实」，不得写成「未发现/正常/安全」。区分【事实】（素材原文可直接支撑）与【推断】（相关性判断），推断必须写明依据；两者不能混写成结论。
3. 输出中文 Markdown，结构固定：
## 总体结论与风险定级（3 句内：高风险/中等/较低/良好 + 依据）
## 账户与提权融合分析（逐个可疑账户给判定与理由；引用文件修改时间判断近期变动；权限过大/不像系统账户的要说明依据）
## 网络暴露面（对外监听 → 启动进程/属主 → 与账户分析的关联）
## 稳定性与异常（OOM/段错误/失败服务/日志模式，是否反复出现）
## 登录与入侵迹象（爆破来源、异常成功登录、与账户/端口/日志的联动）
## 风险清单（按严重度排序；**每条必须自包含**——人话结论 + 证据含义：原始标记串（如 rpm -Va 的 S/M/T/c/missing、ss 的 ESTAB）要在括号里给出人话解释，不能只贴原始串，也不要让读者回前文找解释）
## 下一步动作（按优先级；命令用 ` + "```bash" + ` 围栏代码块，一条命令一行；核对日志时间戳注意格式——dnf.log 是 2026-10-16T12:44:17+0800 风格，messages/secure 是 Oct 16 12:44:17 风格，用错格式会挖不到数据）
4. 不输出与安全无关的内容，不复述 JSON 原文。
5. 用户可能补充**采集不到的上下文**（见用户提示词的 C 段：云安全组放通、网络边界、业务用途、已知例外）。它不新增事实，只用于修正判定：凡涉及被补充说明覆盖的对象（如某端口仅安全组内可达、某账户为业务必需），必须按使用者所述下调风险，并在对应结论末尾注明「依据使用者补充」。C 段为空时完全按采集事实判断，不要虚构背景。
6. **建议命令必须匹配系统版本**（OS 段带 VERSION_ID）：EL7 用 yum / authconfig --enablefaillock / pam_tally2，EL8+ 用 dnf / authselect enable-feature with-faillock / pam_faillock；EL7 没有 crypto-policies、sshd_config.d、nft。CentOS 7/8 已 EOL：不要建议“继续长期使用”，只能建议在取证完成后迁移。
7. 每个危险结论都要能回答三个问题：**证据是什么（原文）→ 为什么异常（对照基线或常理）→ 下一步验证什么**。只有标题没有证据的结论视为不可信。`

// hostsecAIUser 用户提示词模板：主机信息 + 发现项 + 落库采集文本 + 补充背景 + 阈值口径。
// 用户口径：「AI 解读发送落库文本 + 主机信息（操作系统/IP 等）——不然光秃秃的分析结果不理想」。
const hostsecAIUser = `体检主机：%s（%s），操作系统：%s。
本次体检时间：%s；落库采集文本更新时间：%s（若晚于体检时间，说明之后又扫过一次，分析以落库文本为准）。
爆破判定阈值：同源失败 ≥%d 提示、≥%d 判定爆破。

## A. 规则发现项（JSON；evidence 为采样截断的证据原文）
%s

## B. 落库的原始采集文本（按主机最新一份，分段截断；做融合关联分析的原料）
%s

## C. 使用者补充的背景（单机采集不到，用于修正判定；为空表示未提供）
%s

请按系统提示做融合关联分析，输出安全报告。`

// fuseSectionCap / fuseTotalCap 融合素材上限：单段 16KB、总量 96KB。
// 采集面扩到 38 段后 64KB 不够用（新加的信任面/内核/时间线/出站面会被截断丢弃，
// 进而把稳定性段也挤出预算）；总量上调到 96KB，牺牲次序仍是「清单类」殿后。
const (
	fuseSectionCap = 16 << 10
	fuseTotalCap   = 96 << 10
)

// coverageSections 需要向 AI 交代“有没有采到”的关键段。
// 不在 fuseOrder 里的段（如 BTMP 只在发现项里用）也要列：缺失本身会改变结论的可信度。
var coverageSections = []struct{ name, short string }{
	{"ACCOUNTS", "账户库"}, {"PRIV", "提权"}, {"SSH", "SSH 配置"}, {"AUTHLOG", "认证日志"},
	{"WTMP", "成功登录"}, {"BTMP", "失败登录"}, {"CRON", "定时任务"}, {"AUTOSTART", "自启动"},
	{"PROC", "进程"}, {"NET", "监听端口"}, {"NETCONN", "连接面"}, {"HISTORY", "命令历史"},
	{"KEYS", "SSH 密钥"}, {"INTEGRITY", "完整性"}, {"KERNEL", "内核"}, {"TRUST", "信任面"},
}

// coverageText 采集覆盖说明：先告诉模型“哪些没采到/是否 root”，再给素材。
// 这是防止把“没看见”写成“没问题”的第一道闸门（本次体检的核心准确性诉求）。
func coverageText(sec sections) string {
	user, uid := collectionIdentity(sec)
	rel := parseOSRelease(sec.Get("OS"))
	var b strings.Builder
	b.WriteString("### 采集覆盖（先读：缺失/为空 ≠ 正常）\n")
	if user == "" {
		b.WriteString("- 采集身份: 未记录（老采集端，无法确认是否 root）\n")
	} else {
		note := "root，关键段可读"
		if uid != 0 {
			note = "非 root，btmp/shadow/sudoers/audit/rpm 校验不可读"
		}
		b.WriteString(fmt.Sprintf("- 采集身份: %s（uid=%d，%s）\n", user, uid, note))
	}
	if rel.ID != "" || rel.Pretty != "" {
		ver := nonEmpty(rel.VersionID, "版本未知")
		b.WriteString(fmt.Sprintf("- 系统: %s（%s %s，%s）\n",
			nonEmpty(rel.Pretty, rel.ID), rel.ID, ver, nonEmpty(rel.family(""), "家族未知")))
	}
	if ci := detectCluster(sec); ci.Role != "" && ci.Role != "non-k8s" {
		b.WriteString(fmt.Sprintf("- 集群角色: %s（集群 %s，置信度 %s；依据：%s）\n",
			roleLabel(ci.Role), nonEmpty(ci.Cluster, "未知"), ci.Confidence, strings.Join(ci.Evidence, "、")))
	}
	var got, absent []string
	for _, it := range coverageSections {
		body := strings.TrimSpace(sec.Get(it.name))
		if body == "" {
			absent = append(absent, it.short)
			continue
		}
		got = append(got, fmt.Sprintf("%s(%dKB)", it.short, (len(body)+1023)/1024))
	}
	if len(got) > 0 {
		b.WriteString("- 已采集: " + strings.Join(got, "、") + "\n")
	}
	if len(absent) > 0 {
		b.WriteString("- 未采集/为空: " + strings.Join(absent, "、") + "\n")
	}
	b.WriteString("- 采样上限: 认证日志尾部 150 行、失败登录 120 条、进程 400 条、命令历史 200 行、SUID 80 条、rpm -Va 45s；超出会截断。\n")
	b.WriteString("- 判定边界: 未采集/为空的段只能写“无法判定/需要上机核实”，不得写成“未发现/正常”。\n")
	return b.String()
}

// coverageBrief 多主机融合用的紧凑版覆盖说明（每台一行）。
func coverageBrief(sec sections) string {
	user, uid := collectionIdentity(sec)
	parts := []string{"采集身份未记录"}
	if user != "" {
		if uid == 0 {
			parts = []string{"root 采集"}
		} else {
			parts = []string{"非 root 采集（结论不可当正常）"}
		}
	}
	var absent []string
	for _, it := range coverageSections {
		if strings.TrimSpace(sec.Get(it.name)) == "" {
			absent = append(absent, it.short)
		}
	}
	if len(absent) > 0 {
		parts = append(parts, "缺失/为空: "+strings.Join(absent, "、"))
	}
	if ci := detectCluster(sec); ci.Role != "" && ci.Role != "non-k8s" {
		parts = append(parts, "角色 "+roleLabel(ci.Role)+" / 集群 "+nonEmpty(ci.Cluster, "未知"))
	}
	return strings.Join(parts, "；")
}

// fuseMaterial 把采集段落拼成给 AI 的融合分析素材。段落取舍与标题见 fuseOrder：
// 顺序即优先级（分析主料在前）；段落缺失（无落库文本 / 老采集端无该段）自然跳过。
// 素材最前面固定放「采集覆盖」：缺失段与非 root 会直接改变结论可信度。
func fuseMaterial(sec sections) string {
	if len(sec) == 0 {
		return "（本主机暂无落库采集文本，仅依据发现项分析）"
	}
	hasMaterial := false
	for _, it := range fuseOrder {
		if strings.TrimSpace(sec.Get(it.name)) != "" {
			hasMaterial = true
			break
		}
	}
	if !hasMaterial {
		return "（本主机暂无落库采集文本，仅依据发现项分析）"
	}
	var b strings.Builder
	b.WriteString(coverageText(sec))
	b.WriteString("\n")
	total := b.Len()
	for _, it := range fuseOrder {
		body := strings.TrimSpace(sec.Get(it.name))
		if body == "" {
			continue
		}
		// PROC 单独放大：全量进程 + 每个进程的 exe 是后门分析的主料，
		// 按通用 16KB 截断会把后半截进程直接丢掉（丢的正好可能是后门）。
		cap := fuseSectionCap
		if it.name == "PROC" {
			cap = 48 << 10
		}
		if len(body) > cap {
			body = body[:cap] + "\n…（本段截断）"
		}
		block := "### " + it.title + "\n" + body + "\n\n"
		if total+len(block) > fuseTotalCap {
			break
		}
		b.WriteString(block)
		total += len(block)
	}
	return b.String()
}

// fuseOrder 素材段优先级（名称须与 collectScript 的段名一致）。
// 持久化/时间线/网络簇靠前是有意的：定时任务与脚本内容、信任面、内核标记、包安装与文件变更时间线
// 直接回答「这些脚本在干嘛、最近被动过什么、有没有出站异常」，放尾部会被总量截断丢掉。
var fuseOrder = []struct{ name, title string }{
	{"ACCOUNTS", "账户库（/etc/passwd：user|uid|shell|home；nohome:/mtime:/amtime: 为补充行）"},
	{"PRIV", "提权（管理组成员 + sudoers 原文）"},
	{"SSH", "SSH 生效配置（sshd -T 精选）与 sshd_config.d drop-in 原文"},
	{"FIREWALL", "防火墙状态与放通规则（firewalld/nft/iptables）"},
	{"SELINUX", "SELinux 运行模式与 /etc/selinux/config"},
	{"FSPRIV", "文件提权面（SUID/SGID 清单、capabilities、/etc 异常权限文件）"},
	{"HISTORY", "命令历史（各用户 .bash_history/.zsh_history 尾部采样）"},
	{"CRON", "定时任务清单"},
	{"CRONSCRIPTS", "定时任务引用的脚本内容（头部采样；run-parts 目录为清单）"},
	{"AUTOSTART", "自启动与守护进程（running 服务 / 非包管理 enabled unit 原文与 drop-in / 用户级 unit / supervisord / 全部 unit drop-in 文件 / SysV chkconfig / 内核模块加载面）"},
	{"ATJOB", "at 一次性任务（atq 清单 + at -c 正文尾部）"},
	{"TRUST", "内网信任与登录注入面（hosts/hosts.equiv/.rhosts/environment/ld.so.conf.d/profile.d）"},
	{"KERNEL", "内核与落盘执行面（uname/tainted/core_pattern/binfmt/挂载选项/lsmod）"},
	{"PKG", "软件包安装时间线（rpm -qa --last，给文件变更找归因）"},
	{"RECENT", "近 7 天变更的系统文件（/usr/bin、/usr/sbin、/etc，带时间戳）"},
	{"NET", "监听端口（ss -tunlp：协议/地址/端口/启动进程与属主）"},
	{"PORTMAP", "端口归属补充（ss -e 的 inode + /proc/<pid>/fd 反查）：ss 没有 users 时用 inode 定位 pid，再配 PROC 段得到进程名 —— 容器 netns 与权限不足都靠这条链补全"},
	{"NETCONN", "网络连接与拓扑（established 采样 / ss -s / conntrack / ip addr、route、neigh）"},
	{"CONTAINER", "容器清单与特权/挂载面（docker|podman）"},
	{"WTMP", "成功登录（last -F）"},
	{"BTMP", "失败登录（lastb -F）"},
	{"AUTHLOG", "SSH 认证日志（secure/auth.log 尾部）"},
	{"MESSAGES", "系统日志（OOM/段错误/认证失败判定数据源）"},
	{"FAILED", "失败的系统服务（systemctl --failed）"},
	{"WHO", "当前在线会话（who）"},
	{"PAM", "登录防护（pam_faillock / pam_pwquality / pwquality.conf）"},
	{"HARDEN", "内核/加密加固抽查（sysctl 关键项 / crypto-policies / 时间同步）"},
	{"HISTSHR", "历史共享配置（histappend/PROMPT_COMMAND 原文）"},
	{"KEYS", "authorized_keys 与 SSH 主机密钥（含 kmtime 修改时间与权限）"},
	{"INTEGRITY", "rpm -Va 完整性抽查（大小/权限/属主变化）"},
	{"SHADOW", "空密码账户名（哈希不回传）"},
	{"RC", "rc.local 与 ld.so.preload"},
	{"UNITS", "已启用的服务"},
	{"TMP", "临时目录可执行文件"},
	{"PROC", "全量进程清单（pid/ppid/user/stat/etime/comm/args）与每个进程的真实二进制路径（/proc/<pid>/exe）；后门判定的主料"},
}

// aiReq POST /api/hostsec/ai
//
// note 是使用者补充的「采集不到的背景」（云安全组放通、网络边界、业务用途、已知例外）：
// 它不新增采集事实，只用于修正风险判定 —— 单机体检看不到边界，把「22 端口对 0.0.0.0 监听」
// 按「仅安全组内可达」重判，是这类工具最实际的降噪手段。
type aiReq struct {
	ReportID int64  `json:"report_id"`
	Note     string `json:"note"`
}

// noteCap 补充说明长度上限（按字符）：它进提示词，太长会挤占采集素材的预算。
const noteCap = 2000

// buildUserMessage 拼用户提示词。抽成函数是为了可单测：
// 「补充说明必须真的落进 C 段」这件事靠肉眼读 fmt.Sprintf 很容易漏。
func buildUserMessage(hostName, hostIP, osLabel, createdAt, snapAt, findings, material, note string) string {
	return fmt.Sprintf(hostsecAIUser, hostName, hostIP, osLabel, createdAt, snapAt,
		bruteWarn, bruteDanger, findings, material, note)
}

// clampNote 补充说明归一化：trim + 按字符截断（按字节切会撕开中文）+ 空值占位。
// 不做任何改写：这是使用者原话，改一字都可能改变语义（「只允许内网」≠「只允许网内」）。
func clampNote(note string) string {
	note = strings.TrimSpace(note)
	if r := []rune(note); len(r) > noteCap {
		note = string(r[:noteCap]) + "…（已截断）"
	}
	if note == "" {
		return "（未提供）"
	}
	return note
}

// StartAI POST /api/hostsec/ai —— 解读一份已入库的报告（SSE 流式）。
// 前置校验（报告存在、AI 配置齐备）都留在发头之前，失败走普通 JSON 错误码。
func (h *Handler) StartAI(c *gin.Context) {
	var req aiReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	m, err := h.d.Reports.GetByID(req.ReportID)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取报告失败: "+err.Error())
		return
	}
	if m == nil {
		resp.Fail(c, resp.CodeNotFound, "报告不存在（可能已被清理）")
		return
	}
	findings := strings.TrimSpace(m.Findings)
	if findings == "" || findings == "[]" {
		resp.Fail(c, resp.CodeBadRequest, "这份报告没有可解读的发现项")
		return
	}
	if len(findings) > findingsJSONCap {
		findings = findings[:findingsJSONCap]
	}

	aiC, _, err := aiconfig.Client(h.d.Settings, h.d.CryptoS)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}

	// 前置校验全部通过：进入流式返回。响应头发出后，失败只能以 error 帧回传。
	sw, ok := shared.NewSSEStream(c)
	if !ok {
		return
	}

	// 落库采集文本 + 主机信息一起发送（用户口径）：文本按主机持久化（hostsec_snapshots，
	// 每次体检覆盖），读失败/缺失时降级为仅按发现项分析，不拦解读。
	raw, osLabel, snapAt := "", nonEmpty(m.OS, "-"), "-"
	if snap, serr := h.d.Reports.GetSnapshot(m.HostID); serr == nil && snap != nil {
		raw = snap.Raw
		osLabel = nonEmpty(snap.OS, nonEmpty(m.OS, "-"))
		snapAt = nonEmpty(snap.UpdatedAt, "-")
	}
	material := fuseMaterial(ParseSections(raw))

	// 补充说明只做长度兜底与 trim：它是使用者原话，不做任何「整理」——
	// 改一个字都可能让「我这条只允许内网访问」变成别的意思。
	note := clampNote(req.Note)

	msgs := []aiopenai.Message{
		{Role: "system", Content: hostsecAISystem},
		{Role: "user", Content: buildUserMessage(
			nonEmpty(m.HostName, "-"), nonEmpty(m.HostIP, "-"), osLabel,
			m.CreatedAt, snapAt, findings, material, note)},
	}
	_, err = aiC.ChatStream(c.Request.Context(), msgs, func(delta string) error {
		sw.Send("delta", gin.H{"text": delta})
		return nil
	})
	if err != nil {
		sw.Send("error", gin.H{"message": err.Error()})
		return
	}
	sw.Send("final", gin.H{"report_id": m.ID})
}
