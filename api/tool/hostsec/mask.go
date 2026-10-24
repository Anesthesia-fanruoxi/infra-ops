// mask.go 采集文本的口令/密钥掩码（用户口径：口令由后端统一做掩码过滤）。
//
// 唯一收口点在 api.go collectOne——SSH 拉回的原文在**进一切下游之前**先过 maskSecrets()：
// raw.txt 落盘、快照入库、规则证据、AI 融合素材拿到的都是掩码后的文本，明文只留在主机上
// （历史快照里的旧明文随下一次分析 UPSERT 自然覆盖）。
//
// 口径：**保留形态、掩掉值**——「这里有个明文口令 / 有把私钥」的证据价值不变（判定与整改
// 建议不受影响，AI 提示词已说明值被掩码），值统一换成 ******。
// 精度优先：宁少掩一点，也不能把证据正文改花——find 的 -perm/-print0/-path、cp/mkdir 的
// 独立 -p、/etc/passwd 路径、PasswordAuthentication 这类高频形态都是实测最容易踩的假阳性。
package hostsec

import (
	"regexp"
	"strings"
)

var (
	// 私钥块整段掩码（含 OPENSSH 格式）：脚本里贴私钥是常见部署陋习，键体无分析价值。
	maskPEM = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)
	// 命令行 basic auth：`-u user:pass` / `--user=user:pass`（ES/curl 高频形态）。要求值里带冒号，
	// `-u root`（无冒号）与 `mysql -u root -p` 这种都不会进来。
	maskBasicAuth = regexp.MustCompile(`((?:^|\s)(?:-u|-U|--user|--username)[= ]\s*)([^\s:]+):([^\s'"]+)`)
	// --password=x（无歧义，恒掩码）。
	maskLongPw = regexp.MustCompile(`(--password[= ]\s*)\S+`)
	// -pXXX 附连形态（mysql 风格，逐匹配走 maskShortPw 回调做旗标排除）。
	maskShortPw = regexp.MustCompile(`(^|\s)-p\S+`)
	// 形如命令行旗标的值（-perm/-print0/-path/-pid…）：纯小写字母 + 可带数字结尾，放过。
	maskFlagLike = regexp.MustCompile(`^[a-z]+\d*$`)
	// KEY=VALUE / KEY: VALUE 形态。前缀排除 `/`：/etc/passwd、/usr/bin/passwd 这类路径不能误伤；
	// 下划线后缀要命中（es_pwd= 正是实测泄露的那条）。access_key_id / passphrase 覆盖云厂商与
	// 自研服务的 Environment 惯用名（systemd unit 与 supervisord 配置里高频）。
	maskSecretKV = regexp.MustCompile(`(?i)((?:^|[^/])(?:password|passphrase|passwd|pass|pwd|token|secret|api[_-]?key|access[_-]?key(?:[_-]?id)?|secret[_-]?key|private[_-]?key|credential))\s*[=:]\s*\S+`)
	// URL 内嵌凭据：https://user:pass@host（保留 host，掩掉凭据）。
	maskURLCred = regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`)
	// Authorization 头整行取值掩码（Basic/Bearer 一并）；裸 Bearer token 单独兜底。
	maskAuthHdr = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)[^\n]+`)
	maskBearer  = regexp.MustCompile(`(?i)\bbearer\s+\S+`)
	// NOPASSWD 是 sudoers 的免密授权标记而非口令：KV 规则会把「NOPASSWD:ALL」吃成
	// 「NOPASSWD=******」（实测报告里踩到，AI 复述时丢了 ALL 语义）。KV 之前先抠出来、之后还原。
	maskNoPasswd = regexp.MustCompile(`(?i)NOPASSWD`)
)

// maskShortPwReplace -pXXX 的替换回调：值像旗标（-perm/-print0/-print/-path/-pid）就原样放过，
// 其余一律掩码。RE2 不支持 lookahead，排除逻辑只能放在回调里做。
// 值里带引号/符号/大写（-pP@ss、-p'x'、-p123456）→ 掩码；纯小写字母（-ppassword）会漏——
// 与「find -perm 不能被改花」权衡后的取捨，KV/basic-auth 两条规则兜住常见泄露形态。
func maskShortPwReplace(m string) string {
	val := m[2:]
	if !strings.HasPrefix(m, "-p") {
		val = m[3:] // 前导空白
	}
	if maskFlagLike.MatchString(val) {
		return m
	}
	return m[:len(m)-len(val)] + "******"
}

// maskSecrets 把采集原文里的口令/私钥值换成 ******。顺序：整块（PEM）→ 组合形态
// （basic auth / auth 头）→ 单值形态（-p / KEY=VALUE / URL）。重复调用幂等。
func maskSecrets(s string) string {
	s = maskPEM.ReplaceAllString(s, "-----BEGIN PRIVATE KEY-----（私钥内容已掩码）-----END PRIVATE KEY-----")
	s = maskBasicAuth.ReplaceAllString(s, "$1$2:******")
	s = maskAuthHdr.ReplaceAllString(s, "$1******")
	s = maskBearer.ReplaceAllString(s, "Bearer ******")
	s = maskLongPw.ReplaceAllString(s, "$1******")
	s = maskShortPw.ReplaceAllStringFunc(s, maskShortPwReplace)
	s = maskNoPasswd.ReplaceAllString(s, "\x01NOPASSWD\x01")
	s = maskSecretKV.ReplaceAllString(s, "$1=******")
	s = strings.ReplaceAll(s, "\x01NOPASSWD\x01", "NOPASSWD")
	s = maskURLCred.ReplaceAllString(s, "://******@")
	return s
}
