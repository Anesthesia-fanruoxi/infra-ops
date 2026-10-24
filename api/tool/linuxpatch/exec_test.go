package linuxpatch

import (
	"strings"
	"testing"
)

// TestFilterExecIDs 服务端护栏：交集（不在扫描结果里的公告绝不执行）、
// 重启拦截（默认拦截，include_restart 才放行）、白名单（shell 元字符进不来）。
func TestFilterExecIDs(t *testing.T) {
	rows := []planRow{
		{HostID: 1, ID: "RLSA-2025:10379", Restart: true},  // 需重启（kernel）
		{HostID: 1, ID: "RLSA-2025:10136", Restart: false}, // 不需重启
		{HostID: 1, ID: "RLSA-2025:10136", Restart: false}, // 同公告多包
		{HostID: 2, ID: "RLSA-2025:9999", Restart: false},  // 别的主机
	}
	got, blocked := filterExecIDs(rows, 1, []string{"RLSA-2025:10379", "RLSA-2025:10136"}, false)
	if strings.Join(got, ",") != "RLSA-2025:10136" || blocked != 1 {
		t.Fatalf("默认拦截需重启公告: got=%v blocked=%d", got, blocked)
	}
	got, blocked = filterExecIDs(rows, 1, []string{"RLSA-2025:10379", "RLSA-2025:10136"}, true)
	if strings.Join(got, ",") != "RLSA-2025:10379,RLSA-2025:10136" || blocked != 0 {
		t.Fatalf("显式放开后应全部执行: got=%v blocked=%d", got, blocked)
	}
	// 交集：不属于本主机的公告要丢弃；白名单：带 shell 元字符的公告号要丢弃；重复要去重
	bad, _ := filterExecIDs(rows, 1, []string{"RLSA-2025:9999", "RLSA-2025:10136;rm -rf /", "RLSA-2025:10136", "RLSA-2025:10136"}, false)
	if len(bad) != 1 || bad[0] != "RLSA-2025:10136" {
		t.Fatalf("交集/白名单/去重不对: %v", bad)
	}
}

// TestDiffFixed 自动验证比对（用户口径「每次执行修复之后自行验证」）：
// 不在新待修复列表里的公告 = 已验证修复；仍在 = 未生效；空输入为空。
func TestDiffFixed(t *testing.T) {
	pending := map[string]bool{"RLSA-2": true}
	fixed, still := diffFixed([]string{"RLSA-1", "RLSA-2", "RLSA-3"}, pending)
	if strings.Join(fixed, ",") != "RLSA-1,RLSA-3" || strings.Join(still, ",") != "RLSA-2" {
		t.Fatalf("比对结果不对: fixed=%v still=%v", fixed, still)
	}
	if f, s := diffFixed(nil, pending); len(f) != 0 || len(s) != 0 {
		t.Fatalf("空输入应为空: %v %v", f, s)
	}
}

// TestParseExecOutputNoOp dnf 报 "Nothing to do"（元数据列了公告但仓库里没有可装更新，内网镜像常见）：
// 块按成功收下但标 no_op，前端据此提示「无更新可装」——否则用户看到「块 ✓ 却未生效」无从判断。
func TestParseExecOutputNoOp(t *testing.T) {
	plan := [][]string{{"RLSA-1"}, {"RLSA-2"}}
	out := "===EXEC-PM===dnf===\n===EXEC-START===\n" +
		"===CHUNK 1/2 START 1760650000 2026-10-16 14:00:00===\n" +
		"No security updates needed, but 479 updates available\nDependencies resolved.\nNothing to do.\nComplete!\n" +
		"===CHUNK-RC 1 0 END 1760650002===\n" +
		"===CHUNK 2/2 START 1760650003 2026-10-16 14:00:03===\n" +
		"Upgrading:\n curl x86_64 1.2-1 -> 1.2-2\nComplete!\n" +
		"===CHUNK-RC 2 0 END 1760650006===\n" +
		"===EXEC-DONE===\n"
	p := parseExecOutput(out, plan)
	if len(p.Chunks) != 2 || !p.Chunks[0].OK || !p.Chunks[0].NoOp || p.Chunks[1].NoOp {
		t.Fatalf("no_op 标记不对: %+v", p.Chunks)
	}
}

// TestVerifyTrustworthy 自动验证可信门槛回归（线上踩过：把常规留样 Samples 当异常信号，
// 只要主机还有待修复公告，验证就一律误报「验证扫描未完成；本次修复结果未能确认」）。
func TestVerifyTrustworthy(t *testing.T) {
	// 正常扫描：有待修复公告（Samples 是公告段前 3 行留样，非空属常规）→ 可信
	parsed := ScanParsed{Advisories: []Advisory{{ID: "RLSA-1"}, {ID: "RLSA-2"}},
		Samples: []string{"RLSA-1 Low/Sec. a-1.el9.x86_64", "RLSA-2 ..."}}
	if !verifyTrustworthy(hostState{Status: "done"}, parsed) {
		t.Fatal("有待修复公告的常规扫描必须可信（Samples 是留样不是异常信号）")
	}
	// 系统已最新（无公告无留样）→ 可信（「全部已修复」场景）
	if !verifyTrustworthy(hostState{Status: "done"}, ScanParsed{}) {
		t.Fatal("空扫描结果应可信")
	}
	// 采集失败 / 元数据缺失 / 公告段有输出但一行未识别 → 不可信
	if verifyTrustworthy(hostState{Status: "error"}, parsed) {
		t.Fatal("采集失败不可信")
	}
	if verifyTrustworthy(hostState{Status: "done", MetaMissing: true}, parsed) {
		t.Fatal("元数据缺失不可信")
	}
	if verifyTrustworthy(hostState{Status: "done"}, ScanParsed{Samples: []string{"garbage line"}}) {
		t.Fatal("公告段有输出但零识别不可信")
	}
}

// TestParseExecOutputKeepsFullOutput 块输出全量留档（用户口径「执行明细没有打全」）：
// 不再裁到 1200 字节——dnf 的 Verifying/Upgraded 清单本身就是要看的明细，裁尾会把开头切在行中间。
func TestParseExecOutputKeepsFullOutput(t *testing.T) {
	marker := "HEAD-MARKER-KEEP-ME"
	body := strings.Repeat("Verifying     : cockpit-356.3-1.el9_8.rocky.0.1.x86_64    6/13\n", 100) // ~6KB
	plan := [][]string{{"RLSA-1"}}
	out := "===EXEC-PM===dnf===\n===EXEC-START===\n" +
		"===CHUNK 1/1 START 1760650000 2026-10-16 14:00:00===\n" +
		marker + "\n" + body +
		"===CHUNK-RC 1 0 END 1760650002===\n===EXEC-DONE===\n"
	p := parseExecOutput(out, plan)
	if len(p.Chunks) != 1 || !strings.Contains(p.Chunks[0].Tail, marker) || len(p.Chunks[0].Tail) < 6000 {
		t.Fatalf("块输出应全量保留（含开头的 %s）: len=%d", marker, len(p.Chunks[0].Tail))
	}
}

// TestChunkIDs 分块：20 条/块、末块不足也成块、空输入空输出。
func TestChunkIDs(t *testing.T) {
	var ids []string
	for i := 0; i < 45; i++ {
		ids = append(ids, "RLSA-2025:1"+string(rune('0'+i%10)))
	}
	chunks := chunkIDs(ids)
	if len(chunks) != 3 || len(chunks[0]) != 20 || len(chunks[1]) != 20 || len(chunks[2]) != 5 {
		t.Fatalf("分块不对: %d 块 %v", len(chunks), chunkSizes(chunks))
	}
	if len(chunkIDs(nil)) != 0 {
		t.Fatal("空输入应无块")
	}
}

func chunkSizes(chunks [][]string) []int {
	out := make([]int, 0, len(chunks))
	for _, c := range chunks {
		out = append(out, len(c))
	}
	return out
}

// TestBuildExecScript 脚本要素：块标记、逗号列表合并、退出码捕获、history 收尾；
// 只读约束之外还有一条硬口径（用户明示）：「执行只需要执行升级命令，不能执行重启命令」——
// reboot/shutdown/systemctl 等一律不得出现，脚本里唯一会改变系统的动作就是 upgrade。
func TestBuildExecScript(t *testing.T) {
	s := buildExecScript([][]string{{"RLSA-2025:10379", "CVE-2026-4631"}, {"RLSA-2025:10136"}})
	for _, marker := range []string{"===EXEC-PM===", "===EXEC-START===",
		"===CHUNK 1/2 START", "===CHUNK 2/2 START",
		"upgrade --advisory=RLSA-2025:10379,CVE-2026-4631", "--advisory=RLSA-2025:10136",
		"===CHUNK-RC 1 $RC END", "===CHUNK-RC 2 $RC END",
		"===CHUNK-HIST 1", "===CHUNK-HIST 2",
		"===HISTORY===", "history list", "===EXEC-DONE==="} {
		if !strings.Contains(s, marker) {
			t.Fatalf("执行脚本缺少要素: %s\n%s", marker, s)
		}
	}
	if !strings.Contains(s, "command -v dnf") || !strings.Contains(s, "command -v yum") {
		t.Fatal("执行脚本要自动识别 dnf/yum")
	}
	// Debian/Ubuntu：apt-get 定向升级（仍是升级动作，不违铁律）
	if !strings.Contains(s, "command -v apt-get") || !strings.Contains(s, "install --only-upgrade") ||
		!strings.Contains(s, "DEBIAN_FRONTEND=noninteractive") {
		t.Fatal("执行脚本要支持 apt-get（Debian/Ubuntu 定向升级）")
	}
	// 命令原文构造：apt 与 dnf 两族各自成形
	if execCmdFor("apt-get", []string{"libc6", "curl"}) != "apt-get -y install --only-upgrade libc6 curl" {
		t.Fatalf("apt 命令构造不对: %s", execCmdFor("apt-get", []string{"libc6", "curl"}))
	}
	if execCmdFor("dnf", []string{"RHSA-1", "RHSA-2"}) != "dnf -y upgrade --advisory=RHSA-1,RHSA-2" {
		t.Fatalf("dnf 命令构造不对: %s", execCmdFor("dnf", []string{"RHSA-1", "RHSA-2"}))
	}
	// 块前后要有时间戳（主机侧本地时间 + epoch，审计留档用）
	if !strings.Contains(s, "$(date +%s) $(date '+%F %T')") {
		t.Fatal("执行脚本缺少块开始时间戳")
	}
	// 铁律（用户明示「远程操作永远不能执行删除重启操作」）：执行脚本只许升级——
	// 删除（rm/remove/erase…）与重启（reboot/systemctl…）类命令一律不得出现，重启永远人工安排。
	for _, forbidden := range []string{
		"reboot", "shutdown", "poweroff", "halt", "systemctl", "service ", "init 6", "restart",
		"rm ", "rm -", "rmdir", "unlink", "remove", "erase", "delete", "truncate",
	} {
		if strings.Contains(strings.ToLower(s), forbidden) {
			t.Fatalf("执行脚本不得包含 %q（只允许升级命令，禁止删除/重启类命令）", forbidden)
		}
	}
}

// TestParseExecOutput 执行输出解析：块 OK/失败、命令原文、起止时间与耗时、块级 dnf 事务号；
// 颜色码/杂讯不影响识别；块数不足由上层判失败。
func TestParseExecOutput(t *testing.T) {
	plan := [][]string{{"RLSA-1", "RLSA-2"}, {"RLSA-3"}}
	out := "===EXEC-PM===dnf===\n" +
		"===EXEC-START===\n" +
		"===CHUNK 1/2 START 1760650000 2026-10-16 14:00:00===\n" +
		"Last metadata expiration check: ...\n" +
		"Upgrading:\n curl x86_64 1.2-1 -> 1.2-2\n" +
		"Complete!\n" +
		"===CHUNK-RC 1 0 END 1760650012===\n" +
		"===CHUNK-HIST 1 128===\n" +
		"===CHUNK 2/2 START 1760650013 2026-10-16 14:00:13===\n" +
		"\x1b[31mError: Transaction failed\x1b[0m\n" +
		"===CHUNK-RC 2 1 END 1760650018===\n" +
		"===CHUNK-HIST 2 129===\n" +
		"===HISTORY===\n" +
		"ID     | Command line             | Date and time    | Action(s)      | Altered\n" +
		"-------------------------------------------------------------------------------\n" +
		"   129 | dnf -y upgrade --adviso | 2026-10-16 14:00 | Upgrade        |    12\n" +
		"===EXEC-DONE===\n"
	p := parseExecOutput(out, plan)
	if len(p.Chunks) != 2 {
		t.Fatalf("应解析出 2 块: %+v", p.Chunks)
	}
	c1 := p.Chunks[0]
	if !c1.OK || c1.Index != 1 || strings.Join(c1.IDs, ",") != "RLSA-1,RLSA-2" ||
		c1.Cmd != "dnf -y upgrade --advisory=RLSA-1,RLSA-2" ||
		c1.StartedAt != "2026-10-16 14:00:00" || c1.DurationMs != 12000 || c1.HistoryID != "128" {
		t.Fatalf("块 1 解析不对: %+v", c1)
	}
	c2 := p.Chunks[1]
	if c2.OK || c2.RC != 1 || !strings.Contains(c2.Tail, "Transaction failed") ||
		c2.DurationMs != 5000 || c2.HistoryID != "129" {
		t.Fatalf("块 2 应为失败并带输出尾/事务号/耗时: %+v", c2)
	}
	if p.PM != "dnf" || p.HistoryID != "129" {
		t.Fatalf("PM/收尾事务号不对: pm=%q hist=%q", p.PM, p.HistoryID)
	}
}
