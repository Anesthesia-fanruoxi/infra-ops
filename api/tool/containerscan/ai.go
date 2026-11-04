// ai.go AI 解读层：把依赖漏洞按 CVE 逐条翻译成中文、给出官方升级方案，并支持导出 Markdown。
//
// 边界：只喂**落库的扫描结果**（组件/版本/漏洞编号/严重度/修复版本/上游公告原文），
// 不接触镜像与仓库凭据。有了 description 才能写清「说明 / 有什么危害」——
// 只给英文标题时模型只能猜，而猜测在安全报告里是最危险的东西。
//
// AI 是增强不是依赖：配置缺失直接报错（普通 JSON 错误码），前端明确提示，不做静默降级。
//
// 报告落库（container_scans.ai_report）：结论跟着这份扫描走，重启/换机/隔天再看都还在，
// 导出 Markdown 也有稳定来源，不必每次重新烧 token。
package containerscan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	"infra-ops/common/aiconfig"
	"infra-ops/common/aiopenai"
	"infra-ops/common/resp"
	"infra-ops/model"
)

const (
	// aiVulnCap 送进模型的漏洞条数上限。
	//
	// 500 是「常见镜像基本全覆盖」的量级（真实数据里 300~400 条居多），
	// 再大的镜像（上千条）仍按严重度+CVSS 取头部 —— 那种规模本来就该先修高危再看别的。
	aiVulnCap = 500
	// aiInputCap 漏洞清单 JSON 的字节上限。逐条累加而不是整段截断：
	// 按字节切会把最后一条 JSON 撕成半截，模型读到坏 JSON 就开始瞎猜。
	// 512KB 保证最坏情况（500 条全带公告原文，约 350KB）也能全进，
	// 不会出现「条数没到上限，却被字节上限悄悄砍掉几十条」。
	aiInputCap = 512 << 10
	// descCap 单条公告原文送模型的长度：落库存 400，送模型再压到 260 ——
	// 成因两三句就能说清，剩下的篇幅挤掉的是别的漏洞。
	descCap = 260
	// exportVulnCap 导出 Markdown 的明细上限（超出在文末注明，不静默丢弃）
	exportVulnCap = 2000
)

// aiSystemPrompt 系统提示词：身份、输入口径、固定输出结构。
//
// 结构是按「组件 → CVE」两级拆的：一段一个组件，组件内每个 CVE 独立成条。
// 这样每条都能单独派给人，也不会出现「一行里塞七个 CVE、说明列读不懂」的表格。
const aiSystemPrompt = `你是容器镜像依赖漏洞分析专家。输入是一次镜像扫描结果：**只包含服务自身的第三方依赖**（语言包，OS 包已被剔除），每条含组件名、当前版本、修复版本、漏洞编号、严重度、英文标题与上游公告原文（description）。

请输出一份**中文 Markdown 报告**，供研发直接照单升级。

【硬约束】
1. 只依据输入。禁止编造影响范围、利用条件、攻击链、CVSS 分数、发布时间。title/description 没写的内容不要延伸；确需判断时写「需结合业务确认」。
2. 严重度一律用中文：严重 / 高危 / 中危 / 低危。输入 JSON 里的 CRITICAL / HIGH 只是数据，输出里不得出现英文严重度。
3. **CVE 是报告的最小单位**：严重与高危的每个 CVE 独立成条；中危 / 低危按组件合并成一行，但每个编号都要列出来。
4. 标题从三级开始（外层已有二级标题），不要输出一级标题。
5. 输入可能只包含高优先级的一部分（用户提示词会说明覆盖了几条）：统计以给出的总量为准，不要按条数推算，也不要声称已覆盖全部。
6. **报告总长控制在 12000 字以内**（代码块不计）。条目多时靠合并与压缩来控制篇幅，但任何 CVE 编号都不能因篇幅被砍掉。

【输出结构】
下面的章节都按这个格式写。
### 风险概览
固定四条，每条以加粗字段名开头。同一条里出现多个组件或条目时，用「+」连接成一行。

- **全量统计**：共 N 条（严重 x / 高危 y / 中危 z / 低危 w），其中 m 条有官方修复版本。
- **高危组件**：按用户提示里的「组件排行」取前 3~5 个，**用有序列表 1. 2. 3. 逐个列出**，序号必须与排行一致（不要重排、不要合并成一行用 + 串起来）。每条形如「1. 组件名 当前版本 → 建议版本（k 条，含 j 条严重：问题一 + 问题二）」，组件内部的多类问题才用 + 连接。
- **可修复性**：可修复占比，以及集中在哪几条升级线上（升哪几个组件就能消掉大头）。
- **无法修复**：把没有官方修复版本的条目用 + 连接列出，每条写「组件 CVE-xxx（原因）」。原因只能来自输入：没有修复版本写「上游暂无修复」，修复版本跨大版本写「需大版本迁移」。一条都没有时写「无」。

### 漏洞详情
**按组件分组**，每个组件一个小节，标题格式固定：
#### 组件名 · 当前版本 → 建议版本
组内**逐条列出该组件的每个 CVE**，格式固定：
- **CVE-XXXX-XXXXX** · 严重度 · 一句话结论
  - 说明：技术成因（把 title/description 翻译成中文技术表达）
  - 危害：被利用后的后果与触发条件（只写输入能支撑的部分）
  - 官方方案：升级到输入给出的修复版本；没有修复版本时写「上游暂无修复，持续关注该 CVE」

详略规则由用户提示末尾的「本次详略要求」决定，严格按它执行：
- 要求「逐条展开」时：中危 / 低危也逐条给（说明与危害可合成一句），每条不超过两行；
- 要求「合并」时：中危 / 低危按组件合并成一行，格式为「- CVE-aaa、CVE-bbb… · 中危 · 一句话危害 → 修复版本」；
- 无论详略，**所有 CVE 编号都必须出现**；同质条目（如同一组件的多条 HTTP/2 DoS）可合并描述，但编号不能丢。

### 修复顺序
3~6 条可执行动作，按「有修复版本 > 被更多组件引用 > 严重度高」排序。每条写明目标版本与对应生态的升级命令：
Go 用 go get 模块@版本；npm 用 npm i 包@版本；Maven 在 pom.xml 改版本（可给 dependencyManagement 片段）；pip 用 pip install -U 包==版本。

### 升级注意
大版本跳跃（坐标变更 / 模块拆分 / API 不兼容）、锁文件与构建缓存、需要回归验证的功能点。没有风险就写「无明显风险」。

【禁止】
不写与本次升级无关的通用安全建议（如「定期更新」「最小权限原则」），不复述 JSON 原文。`

// aiVuln 送进模型的精简结构：字段名短，省上下文。
type aiVuln struct {
	Pkg      string   `json:"pkg"`
	Eco      string   `json:"eco,omitempty"`
	Version  string   `json:"ver"`
	Fixed    string   `json:"fixed,omitempty"`
	CVE      string   `json:"cve"`
	Aliases  []string `json:"alias,omitempty"`
	Severity string   `json:"sev"`
	Title    string   `json:"title,omitempty"`
	Desc     string   `json:"desc,omitempty"`
}

var sevRank = map[string]int{"CRITICAL": 0, "HIGH": 1, "MEDIUM": 2, "LOW": 3, "UNKNOWN": 4}

// sevOrder 严重度排序位次；未知的排最后（直接查 map 会得到 0，把脏数据顶到最前面）。
func sevOrder(s string) int {
	if r, ok := sevRank[s]; ok {
		return r
	}
	return 4
}

// topVulns 按「严重度 → CVSS」排序后截到送入上限。
//
// 先截断再生成：上千条的镜像不设总量上限，模型会拿着几万条清单无从下笔。
// 截断按严重度优先，所以被砍掉的永远是尾部的中低危。
func topVulns(vulns []model.ContainerVuln) []model.ContainerVuln {
	list := append([]model.ContainerVuln(nil), vulns...)
	sort.SliceStable(list, func(i, j int) bool {
		ri, rj := sevOrder(list[i].Severity), sevOrder(list[j].Severity)
		if ri != rj {
			return ri < rj
		}
		if list[i].CVSS != list[j].CVSS {
			return list[i].CVSS > list[j].CVSS
		}
		return list[i].PkgName < list[j].PkgName
	})
	if len(list) > aiVulnCap {
		list = list[:aiVulnCap]
	}
	return list
}

// aiVulnPayload 把**一批**漏洞序列化成 JSON 文本（超预算逐条止损）。
// 返回（payload, 实际条数, 其中高危缺公告原文的条数）。
func aiVulnPayload(vulns []model.ContainerVuln) (string, int, int) {
	var b strings.Builder
	b.WriteString("[")
	sent, noDesc := 0, 0
	for _, v := range vulns {
		desc := strings.TrimSpace(v.Description)
		high := v.Severity == "CRITICAL" || v.Severity == "HIGH"
		// 公告原文只给高危及以上：中低危通常共享同一种成因模板，占了体积却没有信息量
		descOut := ""
		title := truncRunes(v.Title, 200)
		if high {
			descOut = truncRunes(desc, descCap)
		} else {
			title = truncRunes(v.Title, 100)
		}
		item := aiVuln{
			Pkg: v.PkgName, Eco: v.Ecosystem, Version: v.Installed, Fixed: v.Fixed,
			CVE: v.VulnID, Aliases: v.Aliases, Severity: v.Severity,
			Title: title, Desc: descOut,
		}
		seg, err := json.Marshal(item)
		if err != nil {
			continue
		}
		if sent > 0 && b.Len()+len(seg) > aiInputCap {
			break
		}
		if sent > 0 {
			b.WriteString(",")
		}
		b.Write(seg)
		sent++
		// 只有「该给原文却没给」才算缺（老版本扫描没落 description），中低危是有意不给
		if high && desc == "" {
			noDesc++
		}
	}
	b.WriteString("]")
	return b.String(), sent, noDesc
}

// detailRule 详略策略：高危占比高就压缩中低危，占比低就都展开。
//
// 判断标准按实际需要来：中低危不危险也得逐个评估要不要修，
// 所以只有「高危已经占到大头、篇幅明显不够」时才合并它们。
func detailRule(high, total int) string {
	if total <= 0 || high*100/total >= 30 {
		return "严重/高危写全三要素；中危/低危**按组件合并成一行**（列出全部 CVE 编号），把篇幅留给严重与高危。"
	}
	return "严重/高危写全三要素；中危/低危**也逐条展开**（说明与危害可合成一句），每条不超过两行。"
}

// pkgRankRow 组件排行的一行：给模型写「高危组件」用。
type pkgRankRow struct {
	name  string
	ver   string
	fixed string
	crit  int
	high  int
	total int
}

// buildPkgRank 按「严重条数 → 高危条数 → 总条数」降序排出前 n 个组件。
//
// 为什么不让模型自己数：它要在几百条 JSON 里按组件聚合，数错一个，
// 报告里那句「含 7 条严重」就是假的 —— 而这正是决定先修哪个的依据。
// 序号也在这里定好，模型照着写，不会出现「最严重的排第三」。
func buildPkgRank(vulns []model.ContainerVuln, n int) string {
	idx := map[string]*pkgRankRow{}
	var order []string
	for _, v := range vulns {
		row, ok := idx[v.PkgName]
		if !ok {
			row = &pkgRankRow{name: v.PkgName, ver: v.Installed, fixed: v.Fixed}
			idx[v.PkgName] = row
			order = append(order, v.PkgName)
		}
		row.total++
		switch v.Severity {
		case "CRITICAL":
			row.crit++
		case "HIGH":
			row.high++
		}
		// 取语义上最高的修复版本：字符串比较会把 9.0.99 判成大于 9.0.121
		if v.Fixed != "" && versionGreater(v.Fixed, row.fixed) {
			row.fixed = v.Fixed
		}
	}
	rows := make([]*pkgRankRow, 0, len(order))
	for _, name := range order {
		rows = append(rows, idx[name])
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].crit != rows[j].crit {
			return rows[i].crit > rows[j].crit
		}
		if rows[i].high != rows[j].high {
			return rows[i].high > rows[j].high
		}
		return rows[i].total > rows[j].total
	})
	if n > 0 && len(rows) > n {
		rows = rows[:n]
	}
	var b strings.Builder
	for i, r := range rows {
		fmt.Fprintf(&b, "%d. %s %s → %s（%d 条，含 %d 条严重、%d 条高危）\n",
			i+1, r.name, nonEmpty(r.ver, "-"), nonEmpty(r.fixed, "无修复"), r.total, r.crit, r.high)
	}
	return b.String()
}

// versionGreater 轻量版本比较（够用即可）：按 . - + 分段，数字段按数值比，其余按字典序。
func versionGreater(a, b string) bool {
	if b == "" {
		return a != ""
	}
	at, bt := verTokens(a), verTokens(b)
	for i := 0; i < len(at) && i < len(bt); i++ {
		na, aerr := strconv.Atoi(at[i])
		nb, berr := strconv.Atoi(bt[i])
		if aerr == nil && berr == nil {
			if na != nb {
				return na > nb
			}
			continue
		}
		if at[i] != bt[i] {
			return at[i] > bt[i]
		}
	}
	return len(at) > len(bt)
}

func verTokens(v string) []string {
	v = strings.TrimLeft(strings.TrimSpace(v), "=v ")
	return strings.FieldsFunc(v, func(r rune) bool {
		return r == '.' || r == '-' || r == '+' || r == '_'
	})
}

// aiUserMessage 拼用户提示词：镜像信息 + 统计 + 组件排行 + 详略要求 + 漏洞 JSON。
//
// 一次调用把全部（至多 aiVulnCap 条）漏洞一起交给模型，不做分批：
// 分几次写出来的同一份报告，语气与详略对不齐，读起来像三个人拼的文章。
func aiUserMessage(scan *model.ContainerScan, sent, noDesc int, detail, rank, payload string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "镜像：%s\n", nonEmpty(scan.Image, scan.Repo+":"+scan.Tag))
	fmt.Fprintf(&b, "扫描时间：%s · 漏洞库：%s · 引擎：%s %s\n",
		nonEmpty(scan.FinishedAt, "-"), nonEmpty(scan.DBUpdatedAt, "未知"),
		nonEmpty(scan.Engine, "trivy"), scan.EngineVersion)

	// 全部覆盖时不要写「覆盖 N 条」：模型会把这句抄进报告，读起来像「只分析了其中一部分」
	coverage := ""
	if sent < scan.VulnTotal {
		coverage = fmt.Sprintf("；本次分析覆盖 %d 条（按严重度优先）", sent)
	}
	fmt.Fprintf(&b, "统计：严重 %d / 高危 %d / 中危 %d / 低危 %d，共 %d 条（可修复 %d 条）%s\n",
		scan.Critical, scan.High, scan.Medium, scan.Low, scan.VulnTotal, scan.Fixable, coverage)
	if noDesc > 0 {
		fmt.Fprintf(&b, "注意：高危项中有 %d 条缺少上游公告原文，只能依据英文标题描述，成因写保守些，不要推断利用细节。\n", noDesc)
	}

	// 组件排行由后端算好：模型自己聚合容易数错，而「含几条严重」正是排优先级的依据
	if rank != "" {
		b.WriteString("\n【组件排行（按严重条数 → 高危条数 → 总条数排序，写「高危组件」时直接用这个序号，不要重排、不要自己数）】\n")
		b.WriteString(rank)
	}

	fmt.Fprintf(&b, "\n【本次详略要求】%s\n", detail)
	b.WriteString("\n## 依赖漏洞（JSON）\n")
	b.WriteString(payload)
	b.WriteString("\n\n请按系统提示输出 Markdown。")
	return b.String()
}

// aiTimeout 单次生成的总时长上限。
//
// 生成不在请求生命周期里，没有超时就会在模型卡住时留下一个永不结束的 goroutine
// 和永远「进行中」的状态；500 条输入 + 一份长报告，给足 15 分钟。
const aiTimeout = 15 * time.Minute

// StartAI POST /api/containerscan/scan/:id/ai —— AI 解读一份扫描结果（SSE 流式）。
//
// 关键设计：**生成脱离请求生命周期**。
// 用户关掉弹框、切到别的扫描记录、甚至离开页面，HTTP 连接都会断；如果直接用
// c.Request.Context() 跑模型，连接一断生成就被取消，报告白等一场。
// 这里用后台 context 跑生成、结果照常落库，请求上下文只负责「把增量推给当前还连着的客户端」。
// 取消权只有一个来源：用户点「停止生成」（POST /ai/stop）—— 关弹框不断、停进程才断。
// 回访时用 GET 同一路径查状态，或者直接读记录里的 ai_report。
func (h *Handler) StartAI(c *gin.Context) {
	id := shared.ParseID(c)
	scan, vulns, err := h.d.Scans.Get(id)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取扫描结果失败："+err.Error())
		return
	}
	if scan == nil {
		resp.Fail(c, resp.CodeNotFound, "扫描记录不存在（可能已被清理）")
		return
	}
	if scan.Status != "done" {
		resp.Fail(c, resp.CodeBadRequest, "这次扫描还没完成，无法分析")
		return
	}
	if len(vulns) == 0 {
		resp.Fail(c, resp.CodeBadRequest, "这次扫描没有依赖漏洞，无需分析")
		return
	}
	aiC, _, err := aiconfig.Client(h.d.Settings, h.d.CryptoS)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	// 抢占式启动：同一条记录只允许一个生成任务，重复点击直接拒掉
	if !h.aiBegin(id) {
		resp.Fail(c, resp.CodeBadRequest, "这条记录正在分析中，完成后刷新即可查看")
		return
	}

	// 一次调用送全部（至多 aiVulnCap 条），不分批 —— 分段生成的报告会有断裂感。
	list := topVulns(vulns)
	payload, sent, noDesc := aiVulnPayload(list)
	detail := detailRule(scan.Critical+scan.High, scan.VulnTotal)
	// 组件排行由后端算：模型自己聚合几百条容易数错，而「含几条严重」是排优先级的依据
	rank := buildPkgRank(list, 8)
	msgs := []aiopenai.Message{
		{Role: "system", Content: aiSystemPrompt},
		{Role: "user", Content: aiUserMessage(scan, sent, noDesc, detail, rank, payload)},
	}

	// 前置校验全部通过：进入流式返回。响应头发出后，失败只能以 error 帧回传。
	sw, ok := shared.NewSSEStream(c)
	if !ok {
		h.aiFinish(id, "流式通道不可用")
		return
	}

	// deltas 带缓冲转发：缓冲满就丢增量，绝不阻塞生成 ——
	// 落库的是完整文本，丢的只是屏幕上的实时预览。
	deltas := make(chan string, 256)

	// 生成的取消权归「用户点停止」，不归请求：所以 cancel 只能在 goroutine 里 defer，
	// 绝不能挂到 handler 上 —— 那样关弹框（handler 返回）就把生成一起取消了。
	genCtx, genCancel := context.WithTimeout(context.Background(), aiTimeout)
	h.aiAttachCancel(id, genCancel)

	go func() {
		defer genCancel()
		defer close(deltas)
		var buf strings.Builder
		_, runErr := aiC.ChatStream(genCtx, msgs, func(delta string) error {
			buf.WriteString(delta)
			select {
			case deltas <- delta:
			default:
			}
			return nil
		})
		text := strings.TrimSpace(buf.String())
		// 取消优先判定：模型客户端返回的错误未必能被 errors.Is 识别，
		// 直接看 ctx 的最终状态最可靠。
		stopped := errors.Is(runErr, context.Canceled) || genCtx.Err() == context.Canceled
		at := time.Now().Format("2006-01-02 15:04:05")
		switch {
		case stopped:
			// 用户手动停止：半截报告没有价值，不落库，也不算失败
			h.aiStopped(id)
		case runErr != nil:
			h.aiFinish(id, aiFriendlyError(runErr))
		case text == "":
			h.aiFinish(id, "模型没有返回内容，请重试")
		default:
			if e := h.d.Scans.SaveAI(id, text, at); e != nil {
				h.aiFinish(id, "分析已生成，但保存失败："+e.Error())
			} else {
				h.aiFinish(id, "")
			}
		}
	}()

	for {
		select {
		case delta, open := <-deltas:
			if !open {
				// 生成结束：还在线的客户端拿到最终结论或失败原因
				if st := h.aiState(id); st != nil && st.Error != "" {
					sw.Send("error", gin.H{"message": st.Error})
					return
				}
				if cur, _, e := h.d.Scans.Get(id); e == nil && cur != nil {
					sw.Send("final", gin.H{"scan_id": id, "ai_at": cur.AIAt})
					return
				}
				sw.Send("final", gin.H{"scan_id": id})
				return
			}
			sw.Send("delta", gin.H{"text": delta})
		case <-c.Request.Context().Done():
			// 客户端关掉弹框 / 切了记录：停止推送，生成继续，结束时照常落库
			return
		}
	}
}

// AIStatus GET /api/containerscan/scan/:id/ai —— 查询分析是否仍在进行。
// 页面回访（关掉弹框再切回来、刷新页面）靠它判断「要不要等一会儿」。
func (h *Handler) AIStatus(c *gin.Context) {
	id := shared.ParseID(c)
	st := h.aiState(id)
	running, errMsg, stopped := false, "", false
	if st != nil {
		running, errMsg, stopped = st.Running, st.Error, st.Stopped
	}
	resp.OK(c, gin.H{"running": running, "error": errMsg, "stopped": stopped})
}

// StopAI POST /api/containerscan/scan/:id/ai/stop —— 手动停止生成。
//
// 停止是真的打断：取消底层模型请求，半截报告不落库（没价值的残缺结论比没有更糟）。
// 与「关闭弹框」形成对照：关弹框只是不看了，生成继续；点停止才是不生成了。
func (h *Handler) StopAI(c *gin.Context) {
	id := shared.ParseID(c)
	if !h.aiRequestStop(id) {
		resp.Fail(c, resp.CodeBadRequest, "这条记录没有正在进行的分析")
		return
	}
	resp.OK(c, nil)
}

// aiFriendlyError 把「上下文超限」这类模型侧报错翻译成可操作的一句话。
//
// 漏洞多的镜像（几千条）在 8K 上下文的小模型上必然撞墙，原文
// "maximum context length is 8192 tokens" 对使用者没有信息量 ——
// 他需要知道的是「换个模型」或「先修高危」，而不是去看 token 数。
func aiFriendlyError(err error) string {
	msg := err.Error()
	low := strings.ToLower(msg)
	for _, k := range []string{"context_length", "maximum context", "too many tokens", "too long", "reduce the length"} {
		if strings.Contains(low, k) {
			return "输入超出模型上下文长度（本次漏洞较多）：请改用上下文更大的模型，或先处理高危项后再分析。原始信息：" + msg
		}
	}
	return msg
}

// ExportMarkdown GET /api/containerscan/scan/:id/export —— 生成 Markdown 报告。
//
// 返回 JSON（filename + content）而不是直接吐文件流：桌面端由 WebView 调
// FileService.SaveTextFile 走原生保存对话框，浏览器调试环境可以退化成 Blob 下载，
// 两条路都能用同一份内容。
func (h *Handler) ExportMarkdown(c *gin.Context) {
	id := shared.ParseID(c)
	scan, vulns, err := h.d.Scans.Get(id)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取扫描结果失败："+err.Error())
		return
	}
	if scan == nil {
		resp.Fail(c, resp.CodeNotFound, "扫描记录不存在（可能已被清理）")
		return
	}
	resp.OK(c, gin.H{"filename": markdownName(scan), "content": buildMarkdown(scan, vulns)})
}

// buildMarkdown 生成报告正文：头部元信息 + AI 分析（若有）+ 完整漏洞清单。
// AI 分析放前面：它是人读的部分，清单是查证的部分。
func buildMarkdown(scan *model.ContainerScan, vulns []model.ContainerVuln) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 服务依赖漏洞报告 · %s:%s\n\n", mdCell(scan.Repo), mdCell(scan.Tag))
	fmt.Fprintf(&b, "> 镜像：`%s`\n", scan.Image)
	fmt.Fprintf(&b, "> 扫描时间：%s · 漏洞库：%s · 引擎：%s %s\n",
		nonEmpty(scan.FinishedAt, "-"), nonEmpty(scan.DBUpdatedAt, "未知"),
		nonEmpty(scan.Engine, "trivy"), scan.EngineVersion)
	if scan.Digest != "" {
		fmt.Fprintf(&b, "> 镜像摘要：`%s`\n", scan.Digest)
	}
	fmt.Fprintf(&b, "> 统计：严重 %d / 高危 %d / 中危 %d / 低危 %d（共 %d 条，可修复 %d 条）\n",
		scan.Critical, scan.High, scan.Medium, scan.Low, scan.VulnTotal, scan.Fixable)
	b.WriteString("> 范围：只统计服务自身的第三方依赖；镜像 OS 包漏洞（glibc / openssl 等）不在此列\n")
	if scan.AIAt != "" {
		fmt.Fprintf(&b, "> AI 分析生成于：%s\n", scan.AIAt)
	}
	b.WriteString("\n")

	if strings.TrimSpace(scan.AIReport) != "" {
		b.WriteString("## AI 分析\n\n")
		b.WriteString(strings.TrimSpace(scan.AIReport))
		b.WriteString("\n\n")
	}

	b.WriteString("## 漏洞清单\n\n")
	if len(vulns) == 0 {
		b.WriteString("本次扫描没有发现依赖漏洞。\n")
		return b.String()
	}
	b.WriteString("| 严重度 | 漏洞 | 组件 | 生态 | 当前版本 | 修复版本 | 说明 |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- |\n")
	limit := len(vulns)
	if limit > exportVulnCap {
		limit = exportVulnCap
	}
	for _, v := range vulns[:limit] {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s |\n",
			sevLabel(v.Severity), mdCell(v.VulnID), mdCell(v.PkgName), mdCell(v.Ecosystem),
			mdCell(nonEmpty(v.Installed, "-")), mdCell(nonEmpty(v.Fixed, "无")), mdCell(v.Title))
	}
	if len(vulns) > limit {
		fmt.Fprintf(&b, "\n> 清单共 %d 条，报告只列出前 %d 条（完整数据见应用内详情）。\n", len(vulns), limit)
	}
	return b.String()
}

// markdownName 导出文件名：仓库/标签里的分隔符换成下划线，避免被当成目录。
func markdownName(scan *model.ContainerScan) string {
	base := strings.NewReplacer("/", "_", "\\", "_", ":", "_").Replace(scan.Repo)
	if base == "" {
		base = "image"
	}
	if scan.Tag != "" {
		base += "-" + strings.ReplaceAll(scan.Tag, "/", "_")
	}
	return base + "-漏洞报告-" + time.Now().Format("20060102") + ".md"
}

// mdCell 表格单元格转义：竖线是把表格切错列的唯一元凶，换行会让整行塌掉。
func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

// sevLabel 严重度中文标签（导出与人读都用这一份口径）。
func sevLabel(s string) string {
	switch s {
	case "CRITICAL":
		return "严重"
	case "HIGH":
		return "高危"
	case "MEDIUM":
		return "中危"
	case "LOW":
		return "低危"
	}
	return "未知"
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
