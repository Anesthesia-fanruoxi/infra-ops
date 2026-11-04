package containerscan

import (
	"encoding/json"
	"strings"
	"testing"

	"infra-ops/model"
)

// TestAIVulnPayload 送模型的清单必须：合法 JSON、按严重度降序、字段名与提示词对齐。
// 排序错会让 cap 截断把 CRITICAL 截在门外，这是最贵的一类 bug（贵在看不出来）。
func TestAIVulnPayload(t *testing.T) {
	vulns := []model.ContainerVuln{
		{PkgName: "low-pkg", Severity: "LOW", VulnID: "CVE-1", Installed: "1.0"},
		{PkgName: "crit-pkg", Severity: "CRITICAL", VulnID: "CVE-2", Installed: "2.0", Fixed: "2.1",
			Ecosystem: "golang", Description: "Improper validation allows arbitrary code execution."},
		{PkgName: "high-pkg", Severity: "HIGH", VulnID: "CVE-3", Installed: "3.0", CVSS: 9.8},
	}
	// 排序发生在 topVulns（截断前），payload 只负责序列化
	payload, n, noDesc := aiVulnPayload(topVulns(vulns))
	if n != 3 {
		t.Fatalf("送入条数 = %d，期望 3", n)
	}
	if noDesc != 1 {
		t.Fatalf("缺公告原文条数 = %d，期望 1（只统计高危及以上；中低危是有意不给原文）", noDesc)
	}
	var got []aiVuln
	if err := json.Unmarshal([]byte(payload), &got); err != nil {
		t.Fatalf("payload 不是合法 JSON（模型读坏 JSON 会开始瞎猜）：%v\n%s", err, payload)
	}
	if got[0].Pkg != "crit-pkg" || got[0].Severity != "CRITICAL" {
		t.Fatalf("首条应是 CRITICAL，实际 %s/%s", got[0].Pkg, got[0].Severity)
	}
	if got[1].Pkg != "high-pkg" || got[2].Pkg != "low-pkg" {
		t.Fatalf("排序不符：%s, %s", got[1].Pkg, got[2].Pkg)
	}
	if got[0].Fixed != "2.1" || got[0].Eco != "golang" {
		t.Fatalf("修复版本/生态未带上：%+v", got[0])
	}
	if got[0].Desc == "" {
		t.Fatal("公告原文没送进模型：AI 只能靠标题猜成因")
	}
	if got[2].Desc != "" {
		t.Fatal("中低危不应带公告原文：占的是名额，不是信息量")
	}
}

// TestBuildMarkdown 导出体：AI 段在清单前、表格竖线要转义、严重度用中文。
func TestBuildMarkdown(t *testing.T) {
	scan := &model.ContainerScan{
		Repo: "lib/nginx", Tag: "1.25", Image: "registry.local/lib/nginx:1.25",
		VulnTotal: 1, High: 1, Fixable: 1,
		AIReport: "## 风险概览\n\n低风险", AIAt: "2026-10-31 04:00:00",
	}
	vulns := []model.ContainerVuln{{
		VulnID: "CVE-2024-1", PkgName: "golang.org/x/net", Installed: "v0.1", Fixed: "v0.2",
		Severity: "HIGH", Title: "a | b", Ecosystem: "golang",
	}}
	md := buildMarkdown(scan, vulns)

	if !strings.Contains(md, "## AI 分析") || !strings.Contains(md, "低风险") {
		t.Fatal("AI 分析段缺失：报告里最该被读的部分没了")
	}
	if !strings.Contains(md, "a \\| b") {
		t.Fatal("表格单元格里的竖线未转义，整行会错列")
	}
	if !strings.Contains(md, "| 高危 |") {
		t.Fatal("严重度应输出中文标签")
	}
	if !strings.Contains(md, "lib/nginx:1.25") {
		t.Fatal("标题应带上镜像引用")
	}
	if strings.Index(md, "## AI 分析") > strings.Index(md, "## 漏洞清单") {
		t.Fatal("AI 分析应排在清单之前（先给人读，再给人查）")
	}
}

// TestAITaskState 分析任务的状态机：同一记录同一时刻只能有一个生成任务。
//
// 这条约束的实际意义：用户可能连点几次「重新生成」，或在两个页面同时打开同一条记录。
// 没有抢占式启动，后端就会并行跑多个模型请求，最后一句话覆盖前一句，报告变得不三不四。
func TestAITaskState(t *testing.T) {
	h := NewHandler(Deps{})
	if !h.aiBegin(1) {
		t.Fatal("首次启动应当成功")
	}
	if h.aiBegin(1) {
		t.Fatal("同一记录重复启动必须被拒绝")
	}
	if st := h.aiState(1); st == nil || !st.Running || st.Started.IsZero() {
		t.Fatalf("状态应为 running，实际 %+v", st)
	}

	h.aiFinish(1, "模型报错")
	if st := h.aiState(1); st.Running || st.Error != "模型报错" {
		t.Fatalf("失败后应记录原因，实际 %+v", st)
	}
	if !h.aiBegin(1) {
		t.Fatal("失败之后应允许重试")
	}
	h.aiFinish(1, "")

	h.aiForget(1)
	if h.aiState(1) != nil {
		t.Fatal("删除记录后内存状态必须清掉，否则会留孤儿")
	}

	// 手动停止：必须真的取消底层请求，且状态立刻转为 stopped（前端据此停轮询）
	if !h.aiBegin(2) {
		t.Fatal("启动失败")
	}
	canceled := false
	h.aiAttachCancel(2, func() { canceled = true })
	if !h.aiRequestStop(2) {
		t.Fatal("运行中的任务应当可以停止")
	}
	if !canceled {
		t.Fatal("停止没有取消底层生成：模型请求还在跑，token 继续烧")
	}
	if st := h.aiState(2); st.Running || !st.Stopped || st.Error != "" {
		t.Fatalf("停止后状态应为 stopped 且非 running，实际 %+v", st)
	}
	if h.aiRequestStop(2) {
		t.Fatal("已停止的任务再次停止应返回 false")
	}
}

// TestDetailRule 详略自适应：高危占比高才压缩中低危，占比低时全部展开。
func TestDetailRule(t *testing.T) {
	if r := detailRule(163, 332); !strings.Contains(r, "合并") {
		t.Fatalf("高危占 49%% 时应压缩中低危，实际：%s", r)
	}
	if r := detailRule(20, 300); !strings.Contains(r, "逐条展开") {
		t.Fatalf("高危只占 6%% 时应全部展开，实际：%s", r)
	}
	if r := detailRule(0, 0); r == "" {
		t.Fatal("空清单也要给出一个明确的详略要求")
	}
}

// TestBuildPkgRank 组件排行：先比严重条数，再比高危，最后比总数；
// 序号由后端定好，模型照着写就不会出现「最严重的排第三」。
func TestBuildPkgRank(t *testing.T) {
	rank := buildPkgRank([]model.ContainerVuln{
		{PkgName: "netty", Installed: "4.1.48", Fixed: "4.1.137", Severity: "HIGH"},
		{PkgName: "netty", Installed: "4.1.48", Fixed: "4.1.137", Severity: "HIGH"},
		{PkgName: "tomcat", Installed: "9.0.68", Fixed: "9.0.99", Severity: "CRITICAL"},
		{PkgName: "tomcat", Installed: "9.0.68", Fixed: "9.0.121", Severity: "HIGH"},
		{PkgName: "tika", Installed: "1.27", Fixed: "3.2.2", Severity: "CRITICAL"},
	}, 8)
	lines := strings.Split(strings.TrimSpace(rank), "\n")
	if len(lines) != 3 {
		t.Fatalf("应输出 3 行排行，实际 %d：\n%s", len(lines), rank)
	}
	if !strings.HasPrefix(lines[0], "1. tomcat") {
		t.Fatalf("第一条应是严重+高危都最多的 tomcat：\n%s", rank)
	}
	if !strings.Contains(lines[0], "→ 9.0.121") {
		t.Fatalf("建议版本应取组内最高（9.0.121 而不是 9.0.99）：\n%s", rank)
	}
	if !strings.HasPrefix(lines[1], "2. tika") || !strings.HasPrefix(lines[2], "3. netty") {
		t.Fatalf("排序不符：同一严重数下按高危条数排：\n%s", rank)
	}
}

// TestMarkdownName 导出文件名不能带路径分隔符，否则原生保存对话框会当成目录。
func TestMarkdownName(t *testing.T) {
	name := markdownName(&model.ContainerScan{Repo: "apache/hadoop", Tag: "3.3.6"})
	if strings.ContainsAny(name, `/\`) {
		t.Fatalf("文件名带路径分隔符：%s", name)
	}
	if !strings.HasSuffix(name, ".md") {
		t.Fatalf("扩展名不是 .md：%s", name)
	}
	if !strings.Contains(name, "apache_hadoop") {
		t.Fatalf("仓库名的路径分隔符应换成下划线：%s", name)
	}
}
