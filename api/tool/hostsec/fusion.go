// fusion.go 多主机融合分析：把同一批主机的体检结果合成一份「集群视角」的报告。
//
// 为什么值得单独做（用户口径）：单机报告只能回答「这台机器有什么问题」，
// 回答不了「哪台跟别的不一样」——而配置漂移、被改过、被植入后门，恰恰表现为**偏离基线**。
// 所以融合的核心不是把 N 份报告拼起来，而是先在本地做**确定性聚合**：
//   - 多数主机都有 → 基线（系统性缺陷）
//   - 只有个别主机有 → 差异点（优先排查）
//
// AI 只负责解读这张差异表，不做统计（统计交给规则，结论才可复现）。
package hostsec

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	"infra-ops/common/aiconfig"
	"infra-ops/common/aiopenai"
	"infra-ops/common/resp"
	"infra-ops/model"
)

// counterRe 计数型数字：「3 个进程」「5 条规则」里的数字归一到 N，避免同一类问题被拆成好几项。
// 只匹配「数字 + 量词」，端口号、版本号这类语义数字保持原样。
var counterRe = regexp.MustCompile(`\d+\s*(个|项|条|台|次|处|份|种)`)

func normTitle(s string) string { return counterRe.ReplaceAllString(s, "N$1") }

// fusionHost 一台主机的报告摘要。
type fusionHost struct {
	HostID    int64
	Name      string
	IP        string
	OS        string
	CreatedAt string
	Findings  []Finding
}

// aggItem 一项跨主机聚合结果。
type aggItem struct {
	Key    string
	Module string
	Title  string // 代表性标题（取第一台出现的原文）
	Level  string
	Hosts  []string // 出现该问题的主机名
}

// aggResult 聚合结果：差异项（少数主机）+ 基线项（多数主机）。
type aggResult struct {
	Total  int
	Rare   []aggItem // 出现在少数主机上 —— 偏离基线，优先排查
	Common []aggItem // 多数/全部主机都有 —— 系统性配置
}

// aggregateFindings 跨主机聚合。
//
// 只聚合 danger / warn：ok/info 数量多且没有对比价值（每台都一屏）。
// 「少数」的判据是「出现主机数 × 2 < 总主机数」，也就是不到一半。
func aggregateFindings(hosts []fusionHost) aggResult {
	res := aggResult{Total: len(hosts)}
	if len(hosts) == 0 {
		return res
	}
	idx := map[string]*aggItem{}
	var order []string
	for _, h := range hosts {
		seen := map[string]bool{} // 同一台机器里重复的同类项只记一次
		for _, f := range h.Findings {
			if f.Level != "danger" && f.Level != "warn" {
				continue
			}
			key := f.Module + "|" + normTitle(f.Title)
			if seen[key] {
				continue
			}
			seen[key] = true
			it, ok := idx[key]
			if !ok {
				it = &aggItem{Key: key, Module: f.Module, Title: f.Title, Level: f.Level}
				idx[key] = it
				order = append(order, key)
			}
			// 同一项在不同机器上的定级可能不同（比如严重度取决于数量），取更严重的
			if f.Level == "danger" {
				it.Level = "danger"
			}
			it.Hosts = append(it.Hosts, h.Name)
		}
	}
	for _, k := range order {
		it := idx[k]
		if len(it.Hosts)*2 < res.Total {
			res.Rare = append(res.Rare, *it)
		} else {
			res.Common = append(res.Common, *it)
		}
	}
	// 差异项里 danger 排前面，其次按主机数少的优先
	sort.SliceStable(res.Rare, func(i, j int) bool {
		a, b := res.Rare[i], res.Rare[j]
		if (a.Level == "danger") != (b.Level == "danger") {
			return a.Level == "danger"
		}
		if len(a.Hosts) != len(b.Hosts) {
			return len(a.Hosts) < len(b.Hosts)
		}
		return a.Title < b.Title
	})
	sort.SliceStable(res.Common, func(i, j int) bool {
		li, lj := len(res.Common[i].Hosts), len(res.Common[j].Hosts)
		if li != lj {
			return li > lj // 影响面大的排前面
		}
		return res.Common[i].Title < res.Common[j].Title
	})
	return res
}

const fusionSystem = `你是集群安全分析师。输入是**同一批主机**的体检结果（同一套规则、相近时间采集）。

你的价值不在复述单机报告，而在横向对比。必须做到：
1. **找出偏离基线的机器**：同一项检查多数主机正常、个别异常 = 配置漂移或被改过，优先排查。
2. **区分系统性缺陷与个例**：多数主机都有的是基线配置问题（影响面大但已知）；只在一两台出现的才是新线索。
3. **跨机关联**：同名可疑账户、相同外联地址、同一批落地文件出现在多台主机上 = 横向移动的痕迹；
   同一服务在不同机器上监听端口不同 = 配置漂移。
4. 用户可能补充背景（云安全组、网络边界、业务用途），据此修正风险判定，并注明「依据使用者补充」。

输出中文 Markdown，结构固定：
## 集群总体结论（3 句内：整体水平 + 最主要的两个问题）
## 偏离基线的机器（重点：哪台机器有什么别家没有的问题，说明为什么可疑）
## 系统性缺陷（多台共有，给出影响面 N/M 台）
## 横向对比线索（账户/端口/进程/外联的跨机异同）
## 集群级整改优先级（先修影响面大的，再修单机个例）

不要逐台复述单机报告，不要输出与分析无关的客套话。`

type fusionReq struct {
	HostIDs []int64 `json:"host_ids"`
	Note    string  `json:"note"`
}

// Fusion POST /api/hostsec/fusion —— 多主机融合分析（SSE）。
//
// 要求所选主机都已有分析结果：融合是「汇总已有结论」，重新采集是「分析所选」的职责，
// 两件事混在一起会让等待时间不可预期（10 台 × 采集合计可能几分钟）。
func (h *Handler) Fusion(c *gin.Context) {
	var req fusionReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	if len(req.HostIDs) < 2 {
		resp.Fail(c, resp.CodeBadRequest, "至少选择 2 台主机才能做融合分析")
		return
	}
	if len(req.HostIDs) > 20 {
		resp.Fail(c, resp.CodeBadRequest, "一次最多融合 20 台（再多模型也吃不下对比）")
		return
	}

	hosts := make([]fusionHost, 0, len(req.HostIDs))
	var missing []string
	for _, id := range req.HostIDs {
		list, err := h.d.Reports.ListByHost(id, 1)
		if err != nil || len(list) == 0 {
			missing = append(missing, fmt.Sprintf("#%d", id))
			continue
		}
		r := list[0]
		var fs []Finding
		_ = json.Unmarshal([]byte(r.Findings), &fs)
		hosts = append(hosts, fusionHost{
			HostID: r.HostID, Name: r.HostName, IP: r.HostIP,
			OS: r.OS, CreatedAt: r.CreatedAt, Findings: fs,
		})
	}
	if len(missing) > 0 {
		resp.Fail(c, resp.CodeBadRequest,
			"以下主机还没有分析结果，请先点「分析所选」："+strings.Join(missing, "、"))
		return
	}

	aiC, _, err := aiconfig.Client(h.d.Settings, h.d.CryptoS)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	msgs := buildFusionMessages(hosts, req.Note)
	sw, ok := shared.NewSSEStream(c)
	if !ok {
		return
	}
	// 边推边攒：中断（用户关掉弹框）时 ChatStream 返回 ctx 取消，
	// 此时**不落库** —— 半截报告存下来比没有更误导。
	var buf strings.Builder
	if _, err := aiC.ChatStream(c.Request.Context(), msgs, func(delta string) error {
		sw.Send("delta", gin.H{"text": delta})
		buf.WriteString(delta)
		return nil
	}); err != nil {
		sw.Send("error", gin.H{"message": err.Error()})
		return
	}

	// 落库失败不拦结果：报告已经流给用户看了，存不下来只影响「历史记录」。
	names := make([]string, 0, len(hosts))
	ids := make([]int64, 0, len(hosts))
	for _, h := range hosts {
		names = append(names, h.Name)
		ids = append(ids, h.HostID)
	}
	idJSON, _ := json.Marshal(ids)
	recID, saveErr := h.d.Reports.AddFusion(&model.HostsecFusion{
		HostIDs:   string(idJSON),
		HostNames: strings.Join(names, "、"),
		HostCount: len(hosts),
		Content:   buf.String(),
	})
	final := gin.H{"ok": true}
	if saveErr == nil {
		final["id"] = recID
	}
	sw.Send("final", final)
}

// ListFusions GET /api/hostsec/fusions —— 融合分析历史（不含正文）。
func (h *Handler) ListFusions(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	list, err := h.d.Reports.ListFusions(limit)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, err.Error())
		return
	}
	resp.OK(c, gin.H{"list": list})
}

// GetFusion GET /api/hostsec/fusions/:id —— 打开某条历史报告。
func (h *Handler) GetFusion(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		resp.Fail(c, resp.CodeBadRequest, "记录 id 非法")
		return
	}
	m, err := h.d.Reports.GetFusion(id)
	if err != nil {
		resp.Fail(c, resp.CodeNotFound, err.Error())
		return
	}
	resp.OK(c, m)
}

// DeleteFusion DELETE /api/hostsec/fusions/:id
func (h *Handler) DeleteFusion(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		resp.Fail(c, resp.CodeBadRequest, "记录 id 非法")
		return
	}
	if err := h.d.Reports.DeleteFusion(id); err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	resp.OK(c, gin.H{"id": id})
}

// buildFusionMessages 组装融合分析的提示词（抽成纯函数便于单测）。
func buildFusionMessages(hosts []fusionHost, note string) []aiopenai.Message {
	agg := aggregateFindings(hosts)

	var b strings.Builder
	b.WriteString(fmt.Sprintf("## 集群范围（%d 台）\n", len(hosts)))
	for _, h := range hosts {
		b.WriteString(fmt.Sprintf("- %s（%s，%s，体检于 %s）\n", h.Name, h.IP, nonEmpty(h.OS, "未知系统"), h.CreatedAt))
	}

	b.WriteString("\n## 跨机差异（只出现在少数主机上 —— 优先排查）\n")
	if len(agg.Rare) == 0 {
		b.WriteString("（没有发现个别主机的独有异常）\n")
	}
	for _, it := range agg.Rare {
		b.WriteString(fmt.Sprintf("- [%s] %s：%s（%d/%d 台：%s）\n",
			it.Level, it.Module, it.Title, len(it.Hosts), agg.Total, strings.Join(it.Hosts, "、")))
	}

	b.WriteString("\n## 基线项（多数主机都有）\n")
	if len(agg.Common) == 0 {
		b.WriteString("（无）\n")
	}
	for i, it := range agg.Common {
		if i >= 15 {
			b.WriteString(fmt.Sprintf("- …… 另有 %d 项\n", len(agg.Common)-15))
			break
		}
		b.WriteString(fmt.Sprintf("- [%s] %s：%s（%d/%d 台）\n",
			it.Level, it.Module, it.Title, len(it.Hosts), agg.Total))
	}

	b.WriteString("\n## 各主机发现项（只列 danger/warn）\n")
	for _, h := range hosts {
		var items []string
		danger, warn := 0, 0
		for _, f := range h.Findings {
			switch f.Level {
			case "danger":
				danger++
			case "warn":
				warn++
			default:
				continue
			}
			items = append(items, fmt.Sprintf("  - [%s] %s：%s", f.Level, f.Module, f.Title))
		}
		b.WriteString(fmt.Sprintf("\n### %s（%s） danger %d / warn %d\n", h.Name, nonEmpty(h.OS, "-"), danger, warn))
		if len(items) == 0 {
			b.WriteString("  （无）\n")
			continue
		}
		// 单机最多列 20 条，避免总素材爆预算
		for i, s := range items {
			if i >= 20 {
				b.WriteString(fmt.Sprintf("  - …… 另有 %d 条\n", len(items)-20))
				break
			}
			b.WriteString(s + "\n")
		}
	}

	n := strings.TrimSpace(note)
	if r := []rune(n); len(r) > 2000 {
		n = string(r[:2000])
	}
	b.WriteString("\n## 使用者补充的背景（采集不到，用于修正判定）\n")
	if n == "" {
		b.WriteString("（未提供）\n")
	} else {
		b.WriteString(n + "\n")
	}
	b.WriteString("\n请按系统提示做集群级融合分析，输出报告。")

	return []aiopenai.Message{
		{Role: "system", Content: fusionSystem},
		{Role: "user", Content: b.String()},
	}
}
