// autostart.go 系统自启项清单：把采集到的各段文本归一成「重启后会自动起来的东西」。
//
// 动机（用户口径）：机器被入侵后留下的进程，重启即消失；真正活下来的是自启项与定时任务。
// 所以事后处置的第一步是把**所有会自己起来的入口**摊平看一遍，而不是在几十段原文里翻。
//
// 数据来源全部是采集脚本已有的段落，不额外上主机执行命令：
//
//	UNITS     systemd 已启用服务（包管理 + 手工）
//	AUTOSTART 非包管理 unit 原文（ExecStart/User）、用户级 unit、supervisord、
//	          全部 unit drop-in、SysV chkconfig、内核模块加载面
//	CRON      root crontab / /etc/crontab / cron.d / spool 下的定时任务
//	ATJOB     at 一次性任务
//	RC        rc.local 与 ld.so.preload
//	CONTAINER restart=always|unless-stopped 的容器（docker 服务起来它们就起来）
//	TIMERS    systemd 定时器
//
// 只做「归一 + 启发式标记」，最终判断仍交给人/AI：这里的 danger 只是「目标路径或命令
// 落在后门常见落点」，不等于确认恶意。
package hostsec

import (
	"sort"
	"strings"
)

// AutostartItem 一条自启项。字段刻意保持扁平：前端表格一列一项，AI 也能直接读懂。
type AutostartItem struct {
	Source string `json:"source"`           // systemd/systemd-user/drop-in/sysv/cron/at/rc/preload/supervisor/container/timer/module
	Name   string `json:"name"`             // unit 名 / 定时表达式 / 容器名 / 文件路径
	Target string `json:"target,omitempty"` // 真正被执行的命令、脚本或二进制
	User   string `json:"user,omitempty"`   // 运行身份（能拿到时）
	Note   string `json:"note,omitempty"`   // 来源说明 / 包管理归属
	Risk   string `json:"risk,omitempty"`   // "" / warn / danger（仅启发式）
}

// autostartMaxItems 清单上限：一台装了几百个包的服务真能凑出上百条 enabled unit，
// 无上限会把报告接口撑大；超出部分丢弃尾部（排序后已经是最不敏感的那批）。
const autostartMaxItems = 400

// ParseAutostart 从采集段落解析自启项清单（段缺失一律当成「没采到」，返回空切片）。
func ParseAutostart(sec sections) []AutostartItem {
	var items []AutostartItem
	items = append(items, parseUnits(sec.Get("UNITS"))...)
	items = append(items, parseAutostartSection(sec.Get("AUTOSTART"))...)
	items = append(items, parseCron(sec.Get("CRON"))...)
	items = append(items, parseAt(sec.Get("ATJOB"))...)
	items = append(items, parseRC(sec.Get("RC"))...)
	items = append(items, parseContainers(sec.Get("CONTAINER"))...)
	items = append(items, parseTimers(sec.Get("TIMERS"))...)

	items = mergeSystemd(items)
	for i := range items {
		if items[i].Risk == "" {
			items[i].Risk = autostartRisk(items[i].Target)
		}
	}
	sortAutostart(items)
	if len(items) > autostartMaxItems {
		items = items[:autostartMaxItems]
	}
	return items
}

// parseUnits 解析 systemctl list-unit-files --state=enabled 的输出。
// 这层只有名字与状态——ExecStart/User 要等 AUTOSTART 段里「非包管理 unit」补上，
// 两者按 unit 名合并（见 mergeSystemd）。
func parseUnits(body string) []AutostartItem {
	var out []AutostartItem
	for _, raw := range splitLines(body) {
		f := strings.Fields(raw)
		if len(f) < 2 || !strings.HasSuffix(f[0], ".service") {
			continue
		}
		state := f[1]
		if state != "enabled" && state != "enabled-runtime" {
			continue
		}
		out = append(out, AutostartItem{Source: "systemd", Name: f[0]})
	}
	return out
}

// parseAutostartSection 解析 AUTOSTART 段。段内是若干个 "--- xxx ---" 小节，
// 必须按顺序走状态机：同一个 "--- " 前缀在不同小节含义完全不同。
func parseAutostartSection(body string) []AutostartItem {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	var out []AutostartItem

	const (
		stIdle = iota
		stUnit
		stUserUnits
		stSupervisor
		stDropins
		stSysv
		stModules
	)
	st := stIdle
	cur := -1 // out 里正在填充的 unit 下标
	flush := func() { cur = -1 }

	for _, raw := range splitLines(body) {
		line := strings.TrimRight(raw, "\r")
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		// 小节切换
		switch {
		case t == "--- running services ---" || t == "--- non-package enabled units ---":
			flush()
			st = stIdle
			continue
		case t == "--- user units ---":
			flush()
			st = stUserUnits
			continue
		case t == "--- supervisor ---":
			flush()
			st = stSupervisor
			continue
		case t == "--- all drop-ins ---":
			flush()
			st = stDropins
			continue
		case t == "--- sysv init.d ---":
			flush()
			st = stSysv
			continue
		case t == "--- modules-load / modprobe ---":
			flush()
			st = stModules
			continue
		}

		// unit 头可能出现在任何状态下：上一个 unit 的 drop-in 之后紧跟的就是下一个 unit。
		if name, path, ok := parseUnitHeader(t); ok {
			flush()
			out = append(out, AutostartItem{
				Source: "systemd", Name: name,
				Note: "非包管理 unit（不在任何 RPM 包内）：" + path,
			})
			cur = len(out) - 1
			st = stUnit
			continue
		}

		switch st {
		case stUnit:
			// unit 内容：只取三样最关键的（ExecStart 指向什么、谁在跑、工作目录）
			key, val, ok := cutKV(t)
			if !ok || cur < 0 {
				continue
			}
			switch key {
			case "ExecStart":
				if out[cur].Target == "" {
					out[cur].Target = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(val, "-"), "@"))
				}
			case "User":
				if out[cur].User == "" {
					out[cur].User = val
				}
			case "WorkingDirectory":
				if out[cur].Note != "" && !strings.Contains(out[cur].Note, "工作目录") {
					out[cur].Note += "；工作目录 " + val
				}
			}
		case stUserUnits:
			// ls -l 输出，最后一列是文件名
			f := strings.Fields(t)
			if len(f) >= 2 && (strings.HasSuffix(f[len(f)-1], ".service") || strings.HasSuffix(f[len(f)-1], ".timer")) {
				out = append(out, AutostartItem{
					Source: "systemd-user", Name: f[len(f)-1],
					Note: "用户级 unit（登录/开机由用户管理器拉起）",
				})
			}
		case stSupervisor:
			if strings.HasPrefix(t, "--- ") {
				continue // 配置文件路径行，program 名在 [program:x] 里
			}
			if strings.HasPrefix(t, "[program:") {
				name := strings.TrimSuffix(strings.TrimPrefix(t, "[program:"), "]")
				out = append(out, AutostartItem{Source: "supervisor", Name: name})
				cur = len(out) - 1
				continue
			}
			key, val, ok := cutKV(t)
			if !ok || cur < 0 {
				continue
			}
			switch key {
			case "command":
				out[cur].Target = val
			case "user":
				out[cur].User = val
			}
		case stDropins:
			if strings.HasSuffix(t, ".conf") {
				unit := dropinUnit(t)
				out = append(out, AutostartItem{
					Source: "drop-in", Name: t, Target: unit,
					// 不标风险：drop-in 在真实环境里非常常见（代理、LimitNOFILE、资源限制），
					// 全标一遍等于没标；真正要人复核的是「新建的」drop-in，靠 RECENT 时间线判断。
					Note: "给已存在的 unit 追加配置（不改 unit 文件，rpm -Va 查不出新增文件）",
				})
			}
		case stSysv:
			// 只认 chkconfig 明确 :on 的：init.d 目录里躺着但没启用的脚本不算「重启会起来」，
			// 把它们列进来只会稀释清单（目录清单本身由采集段落给 AI 参考）。
			if strings.Contains(t, ":on") {
				name := strings.Fields(t)[0]
				out = append(out, AutostartItem{Source: "sysv", Name: name, Note: "chkconfig 开机启动"})
			}
		case stModules:
			if strings.HasPrefix(t, "--- ") {
				continue
			}
			if strings.HasPrefix(t, "install ") {
				// modprobe install 指令：加载模块时执行任意命令（rootkit 常见手法）。
				// 但 /sbin/modprobe、/bin/true 这类是正常写法（改参数 / 屏蔽模块），不标风险。
				risk := "danger"
				if strings.Contains(t, "/sbin/modprobe") || strings.Contains(t, "/bin/true") {
					risk = ""
				}
				out = append(out, AutostartItem{
					Source: "module", Name: "modprobe install", Target: t,
					Note: "加载内核模块时执行的命令", Risk: risk,
				})
				continue
			}
			if !strings.ContainsAny(t, " \t") {
				out = append(out, AutostartItem{
					Source: "module", Name: t, Note: "modules-load.d：开机加载内核模块",
				})
			}
		}
	}
	flush()
	return out
}

// parseUnitHeader 解析 "unit: xxx.service (/etc/systemd/system/xxx.service)"。
func parseUnitHeader(line string) (name, path string, ok bool) {
	if !strings.HasPrefix(line, "unit: ") {
		return "", "", false
	}
	rest := strings.TrimPrefix(line, "unit: ")
	name, path = rest, ""
	if i := strings.Index(rest, " ("); i > 0 {
		name = strings.TrimSpace(rest[:i])
		path = strings.TrimSuffix(strings.TrimSpace(rest[i+1:]), ")")
	}
	if name == "" {
		return "", "", false
	}
	return name, path, true
}

// dropinUnit 从 drop-in 路径推出它作用的 unit 名：/etc/systemd/system/sshd.service.d/x.conf → sshd.service。
func dropinUnit(path string) string {
	if i := strings.Index(path, ".d/"); i > 0 {
		p := path[:i]
		if j := strings.LastIndex(p, "/"); j >= 0 {
			return p[j+1:]
		}
		return p
	}
	return path
}

// cutKV 拆分 "Key=Value"（systemd unit 与 supervisor 配置通用）。
func cutKV(line string) (key, val string, ok bool) {
	i := strings.Index(line, "=")
	if i <= 0 {
		return "", "", false
	}
	return strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]), true
}

// parseCron 解析 CRON 段：开头是 root 的 crontab，之后每个 "file: <路径>" 切换文件。
// 系统级文件（/etc/crontab、/etc/cron.d/*）的条目在第 6 段带用户名，用户 crontab 没有。
func parseCron(body string) []AutostartItem {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	var out []AutostartItem
	file := "crontab -l（root）"
	system := false
	for _, raw := range splitLines(body) {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "file: ") {
			file = strings.TrimSpace(strings.TrimPrefix(t, "file: "))
			system = strings.HasPrefix(file, "/etc/crontab") || strings.HasPrefix(file, "/etc/cron.d/")
			continue
		}
		// 环境变量行（SHELL=/bin/bash、PATH=…）
		if !strings.Contains(t, " ") && strings.Contains(t, "=") {
			continue
		}
		schedule, user, cmd := parseCronLine(t, system)
		if cmd == "" {
			continue
		}
		out = append(out, AutostartItem{
			Source: "cron", Name: schedule, Target: cmd, User: user,
			Note: "来源 " + file,
		})
	}
	return out
}

// parseCronLine 拆一条 cron：5 段（或 @daily 这类宏）+ 可选用户 + 命令。
func parseCronLine(line string, system bool) (schedule, user, cmd string) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return "", "", ""
	}
	n := 5
	if strings.HasPrefix(f[0], "@") {
		n = 1
	}
	if len(f) <= n {
		return "", "", ""
	}
	schedule = strings.Join(f[:n], " ")
	rest := f[n:]
	if system && len(rest) > 1 {
		user = rest[0]
		rest = rest[1:]
	}
	return schedule, user, strings.Join(rest, " ")
}

// parseAt 解析 ATJOB 段：每个 "--- job N" 之后是 at -c 的正文尾部，取最后一条非空行当命令。
func parseAt(body string) []AutostartItem {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	var out []AutostartItem
	var id string
	var last string
	flush := func() {
		if id == "" {
			return
		}
		out = append(out, AutostartItem{
			Source: "at", Name: "at 任务 #" + id, Target: last,
			Note: "一次性定时任务（执行完即消失，但触发前会一直存在）",
		})
		id, last = "", ""
	}
	for _, raw := range splitLines(body) {
		t := strings.TrimSpace(raw)
		if strings.HasPrefix(t, "--- job ") {
			flush()
			id = strings.TrimSpace(strings.TrimPrefix(t, "--- job "))
			continue
		}
		if id == "" || t == "" {
			continue
		}
		if strings.HasPrefix(t, "marcinDELIMITER") || t == "}" || t == "{" {
			continue
		}
		last = t
	}
	flush()
	return out
}

// parseRC 解析 RC 段：rc.local 的每一行、ld.so.preload 的每一个库。
func parseRC(body string) []AutostartItem {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	var out []AutostartItem
	file := ""
	for _, raw := range splitLines(body) {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "file: ") {
			file = strings.TrimSpace(strings.TrimPrefix(t, "file: "))
			continue
		}
		switch {
		case strings.HasSuffix(file, "rc.local"):
			out = append(out, AutostartItem{
				Source: "rc", Name: "rc.local", Target: t, Note: "开机脚本 /etc/rc.local",
			})
		case strings.HasSuffix(file, "ld.so.preload"):
			out = append(out, AutostartItem{
				Source: "preload", Name: t, Target: t,
				Note: "动态库预加载：对系统所有进程生效，正常业务极少使用", Risk: "danger",
			})
		}
	}
	return out
}

// parseContainers 解析 CONTAINER 段里的 inspect 行：
//
//	/nginx privileged=false restart=always net=bridge mounts=2
//
// 只有 restart=always / unless-stopped 才会随 docker 服务自启；on-failure 重启宿主机后不会拉起。
func parseContainers(body string) []AutostartItem {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	var out []AutostartItem
	for _, raw := range splitLines(body) {
		t := strings.TrimSpace(raw)
		if !strings.Contains(t, "restart=") || !strings.HasPrefix(t, "/") {
			continue
		}
		f := strings.Fields(t)
		name := strings.TrimPrefix(f[0], "/")
		kv := map[string]string{}
		for _, p := range f[1:] {
			if k, v, ok := cutKV(p); ok {
				kv[k] = v
			}
		}
		rs := kv["restart"]
		if rs != "always" && rs != "unless-stopped" {
			continue
		}
		item := AutostartItem{
			Source: "container", Name: name,
			Note: "容器 restart=" + rs + "（docker 服务起来它就会起来）",
		}
		if kv["privileged"] == "true" {
			item.Note += "；privileged（等同宿主 root）"
			item.Risk = "danger"
		}
		out = append(out, item)
	}
	return out
}

// parseTimers 解析 systemctl list-timers：表格最后两列是 timer 与它激活的 unit。
func parseTimers(body string) []AutostartItem {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	var out []AutostartItem
	for _, raw := range splitLines(body) {
		f := strings.Fields(raw)
		for i, tok := range f {
			if !strings.HasSuffix(tok, ".timer") {
				continue
			}
			target := ""
			if i+1 < len(f) {
				target = f[i+1]
			}
			out = append(out, AutostartItem{
				Source: "timer", Name: tok, Target: target,
				Note: "systemd 定时器（替代 cron 的周期任务）",
			})
			break
		}
	}
	return out
}

// mergeSystemd 把 UNITS 与 AUTOSTART 里的同一条 systemd unit 合成一条：
// 前者只有名字，后者带 ExecStart/User 与「非包管理」说明，后者优先。
func mergeSystemd(items []AutostartItem) []AutostartItem {
	idx := map[string]int{}
	out := make([]AutostartItem, 0, len(items))
	for _, it := range items {
		if it.Source != "systemd" {
			out = append(out, it)
			continue
		}
		if i, ok := idx[it.Name]; ok {
			// 已存在：用信息更全的那条覆盖空字段
			prev := &out[i]
			if prev.Target == "" {
				prev.Target = it.Target
			}
			if prev.User == "" {
				prev.User = it.User
			}
			if it.Note != "" && !strings.Contains(prev.Note, "非包管理") {
				prev.Note = it.Note
			}
			continue
		}
		idx[it.Name] = len(out)
		out = append(out, it)
	}
	return out
}

// autostartRisk 启发式标记：只认后门最典型的落点与命令形态，宁缺勿滥——
// 误报多了这一列就没人看了。
func autostartRisk(target string) string {
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		return ""
	}
	dangerMarks := []string{
		"/tmp/", "/var/tmp/", "/dev/shm/", "/dev/tcp/",
		"base64 -d", "base64 --decode", "|sh", "| sh", "|bash", "| bash",
		"nc -e", "ncat -e", "socat tcp", "/proc/self/",
	}
	for _, m := range dangerMarks {
		if strings.Contains(t, m) {
			return "danger"
		}
	}
	warnMarks := []string{"/home/"}
	for _, m := range warnMarks {
		if strings.Contains(t, m) {
			return "warn"
		}
	}
	return ""
}

// sortAutostart 排序：风险高的在前，其次按来源/名称——打开清单第一眼就是最该看的东西。
func sortAutostart(items []AutostartItem) {
	rank := func(r string) int {
		switch r {
		case "danger":
			return 0
		case "warn":
			return 1
		}
		return 2
	}
	sort.SliceStable(items, func(i, j int) bool {
		ri, rj := rank(items[i].Risk), rank(items[j].Risk)
		if ri != rj {
			return ri < rj
		}
		if items[i].Source != items[j].Source {
			return items[i].Source < items[j].Source
		}
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].Target < items[j].Target
	})
}
