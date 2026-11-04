// ai_sql.go 自然语言 → SQL。上下文取自语义目录，不直接读库。
// 生成范围跟会话模式走：只读模式只给查询，可写模式才给写语句（执行侧另有门禁）。
// 相对时间（今天 / 上周…）以提示词里注入的当前时间为基准换算成具体值；字段的时间类型标记
// 在生成语义目录时已随目录写入上下文：日期时间类型用日期字面量，int 时间戳统一按毫秒（13 位）换算。
package mysql

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	"infra-ops/common/aiopenai"
	"infra-ops/common/resp"
	"infra-ops/model"
)

// 提示词按会话的读写模式分两套：生成范围必须与门禁的判断 1（会话模式）一致，
// 否则在只读模式下 AI 仍会先吐出一份写语句（再由守卫拦下），白跑一趟模型。
const sqlPromptHead = `你是 MySQL 查询助手，负责把用户的自然语言需求翻译成可执行的 SQL。
当前时间：%s
规则：
1. %s
2. 只输出 JSON，不要输出任何解释文字，不要用 markdown 代码块包裹；
3. 表名必须写成 ` + "`库名`.`表名`" + ` 的反引号形式；
4. 只用下面给出的表和字段，不要编造不存在的表或字段；
5. 每条语句末尾都写分号；查询需要限制返回量时加 LIMIT；
6. 用户提到「今天 / 昨天 / 本周 / 上周 / 最近 N 天 / 本月」这类相对时间时，按上面的当前时间换算成具体值写进 SQL，不要用 CURDATE()、NOW() 这类函数；同一天用「>= 当天 00:00:00 且 < 次日 00:00:00」表达；
7. 时间条件只有两种写法，跟字段的类型标记走：[date] / [datetime] / [timestamp] 等日期时间类型用字符串字面量（如 '2026-10-09 00:00:00'）；[int 时间戳] 一律换算成毫秒级（13 位）Unix 时间戳数字；没有类型标记时按字段名与说明判断存法，判断为 int 时间戳的同样按毫秒处理；
8. 只写用户明确提出的条件，不要自行添加用户没提到的过滤（如 is_delete = 0、status = 1），即使是常见业务约定也不要加；
9. 如果给了「抽样数据」，它只用来判断字段的取值格式（枚举值、日期写法、金额精度这类），不要当成全量数据，也不要把某个样例值直接写成过滤条件。
输出结构：{"sql":"查询语句","tables":["用到的表名"],"explain":"一句话说明这条 SQL 做了什么"}`

const (
	sqlReadRule  = `当前连接是只读模式：只生成只读查询（SELECT / SHOW / EXPLAIN），绝不生成 INSERT、UPDATE、DELETE、REPLACE、CREATE、ALTER、DROP、TRUNCATE 等写操作；`
	sqlWriteRule = `当前连接是可写模式：查询与写操作都能生成；写操作必须带明确的限定条件（WHERE 或等价的过滤），不要输出无条件的整表 UPDATE / DELETE；`
)

// sqlSystemPrompt 取当前模式对应的提示词，并注入当前时间（相对时间换算的基准）。
func sqlSystemPrompt(mode string) string {
	rule := sqlReadRule
	if mode == ModeWrite {
		rule = sqlWriteRule
	}
	return fmt.Sprintf(sqlPromptHead, nowText(), rule)
}

// nowText 当前时间的中文表达（带星期）：「今天 / 本周」这类相对时间的换算基准。
func nowText() string {
	weekdays := [...]string{"日", "一", "二", "三", "四", "五", "六"}
	now := time.Now()
	return now.Format("2006-01-02 15:04:05") + " 星期" + weekdays[int(now.Weekday())]
}

const sqlUserPrompt = `数据库：%s

可用表（含用途与字段说明；时间相关字段带 [类型] 标记）：

%s

用户需求：%s`

// sqlReply 模型返回的生成结果。
type sqlReply struct {
	SQL     string   `json:"sql"`
	Tables  []string `json:"tables"`
	Explain string   `json:"explain"`
}

type aiSQLReq struct {
	Schema   string `json:"schema" binding:"required"`
	Question string `json:"question" binding:"required"`
	// AllowSample 由前端一次性开关给出：只有它为 true 才读样例行（每表 ≤10 行）。
	// 授权是「一次一给」，后端不做任何缓存或记忆。
	AllowSample bool `json:"allow_sample"`
	// Prev 追加生成的上下文：Question 是最初那个需求（前端固定为首轮原文，不随后续轮次漂移），
	// SQL 是最近一版生成结果。只带一轮——追加一次基本够用，上下文体积恒定。
	Prev *aiSQLPrev `json:"prev"`
}

// aiSQLPrev 上一轮的生成结果（追加生成用）。
type aiSQLPrev struct {
	Schema   string   `json:"schema"`
	Question string   `json:"question"`
	SQL      string   `json:"sql"`
	Tables   []string `json:"tables"`
	Explain  string   `json:"explain"`
}

// sqlFollowupPrompt 追加生成的第二段用户消息：上一版 SQL 已作为 assistant 消息回灌，
// 这里给「上一轮需求 + 本轮追加要求 + 当前目标库」——目标库可能被切过，必须以本次请求为准。
const sqlFollowupPrompt = `当前目标库：%s
最初的需求：%s
最近一版 SQL：见上一条 JSON 的 sql 字段——它是按这个需求与后续追加要求逐步改出来的。
用户在本轮提出追加要求：%s
请在最近一版的基础上按追加要求修改，仍然成立的部分保持不变，按同样的 JSON 结构输出（sql / tables / explain 三个字段都要给全）。`

// 追加上下文里文本字段的截断上限：只带一轮，但要防超长文本把上下文撑爆。
const (
	sqlPrevQuestionMax = 1000
	sqlPrevTextMax     = 2000
	sqlPrevExplainMax  = 500
)

// buildSQLFollowupMessages 组装追加生成的对话尾巴（assistant 上一版 + user 追加要求）。
// 上一轮没有 SQL 时返回 nil，调用方按单轮生成处理。
func buildSQLFollowupMessages(prev *aiSQLPrev, schema, question string) []aiopenai.Message {
	if prev == nil || strings.TrimSpace(prev.SQL) == "" {
		return nil
	}
	assistant := marshalSQLReply(&sqlReply{
		SQL:     truncateRunes(strings.TrimSpace(prev.SQL), sqlPrevTextMax),
		Tables:  prev.Tables,
		Explain: truncateRunes(strings.TrimSpace(prev.Explain), sqlPrevExplainMax),
	})
	if assistant == "" {
		return nil
	}
	return []aiopenai.Message{
		{Role: "assistant", Content: assistant},
		{Role: "user", Content: fmt.Sprintf(sqlFollowupPrompt, schema,
			truncateRunes(strings.TrimSpace(prev.Question), sqlPrevQuestionMax), question)},
	}
}

// marshalSQLReply 把上一版生成结果序列化成 assistant 消息（追加生成用）。
func marshalSQLReply(reply *sqlReply) string {
	b, err := json.Marshal(reply)
	if err != nil {
		return ""
	}
	return string(b)
}

// traceQuestion 调用记录里的问题文本：追加生成加个前缀，翻记录时一眼能分清首轮与追加。
func traceQuestion(question string, followup bool) string {
	if !followup {
		return question
	}
	return "追加：" + question
}

// GenerateSQL POST /api/mysql/:id/ai/sql
func (h *Handler) GenerateSQL(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	var req aiSQLReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	question := strings.TrimSpace(req.Question)
	if question == "" {
		resp.Fail(c, resp.CodeBadRequest, "请先描述你想查什么")
		return
	}
	schema := strings.TrimSpace(req.Schema)
	if schema == "" {
		resp.Fail(c, resp.CodeBadRequest, "请先选择数据库")
		return
	}
	client, aiCfg, err := h.aiClient()
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}

	// 目录范围 = 当前库优先 + 连接内其余库补足：生成的 SQL 一律用 `库名`.`表名` 限定，
	// 跨库查询由这里直接支撑（表数超限时按相关度挑 sqlContextTables 张，上下文不会爆）。
	current, err := h.aiRepo.ListCatalog(conn.ID, schema)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "读取语义目录失败")
		return
	}
	others, err := h.aiRepo.ListCatalogAll(conn.ID)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "读取语义目录失败")
		return
	}
	entries := mergeCatalogEntries(current, others, schema)
	if len(entries) == 0 {
		resp.Fail(c, resp.CodeBadRequest, "还没有任何语义目录，请先在 AI 面板点「生成」或「生成全库目录」")
		return
	}

	// 首轮问题：追加生成时用「上一轮的原话」——否则对话读起来是
	// user 说追加要求 → assistant 答的是上一版 → user 又说一遍追加要求，模型容易答跑偏。
	baseQuestion := question
	if req.Prev != nil && strings.TrimSpace(req.Prev.Question) != "" {
		baseQuestion = truncateRunes(strings.TrimSpace(req.Prev.Question), sqlPrevQuestionMax)
	}
	// 挑表关键词把两轮问题合起来用：追加要求里新提到的表也能被选进上下文
	picked := pickTables(entries, baseQuestion+" "+question, sqlContextTables)
	// 生成范围跟着会话模式走：与门禁的判断 1 同源，两处不能有两套口径
	mode := h.modes.get(conn.ID, defaultMode(conn))

	// —— 前置校验全部通过：进入流式返回 ——
	// 响应头一经发出，后续失败只能以 event: error 帧回传（resp.Fail 是 200+JSON，
	// 前端流式消费端把它识别为业务错误而不是流结束）。
	sw, ok := shared.NewSSEStream(c)
	if !ok {
		return
	}

	// 每次生成都落一条调用记录（含 token 用量）；成功时把记录 id 一并回传前端，
	// 追加进编辑器执行时带回来，两张记录表由此绑定。
	trace := h.beginTrace(aiTraceParams{
		Kind:       model.AILogKindSQL,
		Conn:       conn,
		Schema:     schema,
		Mode:       mode,
		Model:      aiCfg.Model,
		BaseURL:    aiCfg.BaseURL,
		TableCount: len(picked),
		Question:   traceQuestion(question, req.Prev != nil),
	})
	defer trace.done()

	ctx := c.Request.Context()
	userContent := fmt.Sprintf(sqlUserPrompt, schema, catalogContext(picked), baseQuestion)
	// 采样：用户明确打开开关才读，只读将要进上下文的这几张表，每表最多 10 行。
	// 拿不到就照常生成——样例只影响准确度，不该让生成失败。
	if req.AllowSample {
		if sampleText := h.sampleForSQL(ctx, conn, picked, schema); sampleText != "" {
			userContent += "\n" + sampleText
		}
	}
	msgs := []aiopenai.Message{
		{Role: "system", Content: sqlSystemPrompt(mode)},
		{Role: "user", Content: userContent},
	}
	// 追加生成：把上一轮的 SQL 与追加要求接在首轮对话之后（只带一轮，上下文体积恒定）
	msgs = append(msgs, buildSQLFollowupMessages(req.Prev, schema, question)...)

	// 流式草稿：从模型输出的 JSON 文本里逐段提取 sql / explain 的字符串增量。
	// tables 数组不进草稿——终稿一并给全，草稿阶段推它只会让界面闪动。
	scanner := &shared.JSONStreamScanner{}
	res, err := client.ChatStream(ctx, msgs, func(chunk string) error {
		scanner.Feed(chunk, func(ev shared.JSONStringEvent) {
			if ev.Index >= 0 {
				return
			}
			if ev.Field == "sql" || ev.Field == "explain" {
				sw.Send("delta", gin.H{"field": ev.Field, "text": ev.Delta})
			}
		})
		return nil
	})
	if err != nil {
		trace.fail(err)
		sw.Send("error", gin.H{"message": err.Error()})
		return
	}
	trace.fill(res)
	text := res.Content

	// —— 以下与原同步逻辑一致：解析、门禁、分类，全部以流结束后的完整文本为准 ——
	var reply sqlReply
	if err := unmarshalModelJSON(text, &reply); err != nil {
		perr := fmt.Errorf("解析模型返回失败: %w", err)
		trace.fail(perr)
		sw.Send("error", gin.H{"message": perr.Error()})
		return
	}
	trace.row.Content = truncateRunes(text, logContentMax)
	sqlText := strings.TrimSpace(reply.SQL)
	if sqlText == "" {
		perr := fmt.Errorf("模型没有生成 SQL，请换个说法再试")
		trace.fail(perr)
		sw.Send("error", gin.H{"message": perr.Error()})
		return
	}
	// 每次生成都以分号收尾：前端会把结果追加进编辑器，多条语句拼在一起时每条都要自带终结符
	sqlText = ensureTrailingSemicolon(sqlText)
	if err := guardGeneration(sqlText, mode); err != nil {
		trace.fail(err)
		sw.Send("error", gin.H{"message": err.Error()})
		return
	}
	trace.row.Expr = truncateRunes(sqlText, logSQLMax)

	// 静态分类随结果下发：前端据此标注「查询 / 数据变更 / 结构变更」，
	// 并提示追加入编辑器后执行时会走哪一档确认。
	_, an := analyzeSQL(sqlText)
	tables := reply.Tables
	if tables == nil {
		tables = []string{}
	}
	sw.Send("final", model.MySQLAISQLResult{
		SQL:            sqlText,
		Tables:         tables,
		Explain:        strings.TrimSpace(reply.Explain),
		UsedCatalog:    len(picked),
		SQLType:        an.Type,
		StatementCount: len(an.Statements),
		ConfirmLevel:   confirmLevel(mode, an.Type),
		Mode:           mode,
		Usage:          trace.usage(1),
	})
}

// ensureTrailingSemicolon 统一以分号收尾（模型漏写时兜底补上，多写的只保留一个）：
// 生成结果会被前端追加进编辑器，多条语句拼在一起时每条都必须自带终结符。
func ensureTrailingSemicolon(s string) string {
	return strings.TrimRight(s, "; \t\r\n") + ";"
}

// guardGeneration 生成侧守卫：按当前会话模式决定放行的范围。
//
// 只读模式：只放行「单条 DQL」。必须按「多语句切分 + 取风险最高一条」判定，
// 只看首关键词时 `SELECT 1; DROP TABLE t` 会被 SELECT 蒙混过关。
// 可写模式：写语句与多语句都放行（真正确认在执行侧的两段式门禁）。
//
// 两种模式都要挡掉「看着像 SELECT、实际会加锁或往数据库服务器落盘」的写法：
// 这类语句在门禁里被判成 DQL，执行时不会触发确认弹窗。
func guardGeneration(sqlText, mode string) error {
	stmts, an := analyzeSQL(sqlText)
	if len(stmts) == 0 {
		return fmt.Errorf("模型没有生成可执行的语句，请换个说法再试")
	}
	if mode != ModeWrite && (len(stmts) > 1 || an.Type != sqlDQL) {
		return fmt.Errorf("当前是只读模式，AI 只生成查询语句，而模型给出的不是单条只读查询"+
			"（%s · %s，共 %d 条语句），已拒绝返回；需要生成写操作请先切到可写模式",
			an.Kind, an.Type, len(stmts))
	}
	plain := strings.ToUpper(blockCommentRe.ReplaceAllString(sqlText, " "))
	for _, bad := range []string{"FOR UPDATE", "FOR SHARE", "LOCK IN SHARE MODE", "INTO OUTFILE", "INTO DUMPFILE"} {
		if strings.Contains(plain, bad) {
			return fmt.Errorf("模型生成的语句含 %s，会加锁或往数据库服务器落盘，已拒绝返回", bad)
		}
	}
	return nil
}

// mergeCatalogEntries 合并生成上下文：当前库的条目在前（同分时稳定排序会保住这个次序），
// 其余库的条目按库名、表名有序地排在后面；当前库条目不重复入选。
func mergeCatalogEntries(current, all []model.MySQLAICatalogEntry, schema string) []model.MySQLAICatalogEntry {
	out := make([]model.MySQLAICatalogEntry, 0, len(all))
	out = append(out, current...)
	inCurrent := map[string]bool{}
	for _, e := range current {
		inCurrent[e.TableName] = true
	}
	for _, e := range all {
		if e.SchemaName != schema || !inCurrent[e.TableName] {
			out = append(out, e)
		}
	}
	return out
}

// pickTables 挑出与问题最相关的表：表名直接命中问题的置顶，
// 其余按「用途 + 字段说明 + 字段名」与问题用词的重合度补足。
func pickTables(entries []model.MySQLAICatalogEntry, question string, max int) []model.MySQLAICatalogEntry {
	if len(entries) <= max {
		return entries
	}
	kws := keywords(question)
	q := strings.ToLower(question)

	type scored struct {
		e     model.MySQLAICatalogEntry
		score int
	}
	list := make([]scored, 0, len(entries))
	for _, e := range entries {
		name := strings.ToLower(e.TableName)
		score := 0
		if strings.Contains(q, name) {
			score += 1000
		} else if base := strings.TrimPrefix(name, "t_"); base != name && len(base) >= 2 && strings.Contains(q, base) {
			score += 500
		}
		hay := name + " " + strings.ToLower(e.Purpose)
		for _, c := range e.Columns {
			hay += " " + strings.ToLower(c.Name) + " " + strings.ToLower(c.Note)
		}
		for _, k := range kws {
			if strings.Contains(hay, k) {
				score += len([]rune(k))
			}
		}
		list = append(list, scored{e: e, score: score})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].score > list[j].score })

	out := make([]model.MySQLAICatalogEntry, 0, max)
	for i := 0; i < max && i < len(list); i++ {
		out = append(out, list[i].e)
	}
	return out
}

// keywords 切出用于匹配的词：连续英文/数字算整词，中文取 2-gram。
func keywords(q string) []string {
	out := []string{}
	seen := map[string]bool{}
	var ascii, cjk []rune

	add := func(w string) {
		if w == "" || seen[w] {
			return
		}
		seen[w] = true
		out = append(out, w)
	}
	flushASCII := func() {
		if len(ascii) >= 2 {
			add(strings.ToLower(string(ascii)))
		}
		ascii = nil
	}
	flushCJK := func() {
		for i := 0; i+2 <= len(cjk); i++ {
			add(string(cjk[i : i+2]))
		}
		cjk = nil
	}
	for _, r := range q {
		switch {
		case r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			flushCJK()
			ascii = append(ascii, r)
		case r >= 0x4E00 && r <= 0x9FFF:
			flushASCII()
			cjk = append(cjk, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return out
}

// catalogContext 把选中的表拼成紧凑上下文（表用途 + 字段名 + 含义）。
// 类型只为时间相关字段渲染 [类型] 标记：生成 SQL 只需在时间换算上区分存法，
// 其余列的类型不上上下文（省 token）。
func catalogContext(entries []model.MySQLAICatalogEntry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString("表 `")
		b.WriteString(e.SchemaName)
		b.WriteString("`.`")
		b.WriteString(e.TableName)
		b.WriteString("`")
		if e.Purpose != "" {
			b.WriteString("（")
			b.WriteString(e.Purpose)
			b.WriteString("）")
		}
		b.WriteByte('\n')
		for _, c := range e.Columns {
			b.WriteString("  ")
			b.WriteString(c.Name)
			if hint := columnTypeHint(c); hint != "" {
				b.WriteByte(' ')
				b.WriteString(hint)
			}
			if c.Note != "" {
				b.WriteString("  ")
				b.WriteString(c.Note)
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// columnTypeHint 时间相关字段的类型标记：日期时间类型原样标（datetime / date / timestamp…），
// 整数类型结合名字与说明判断是否 Unix 时间戳（统一按毫秒换算，不再标秒 / 毫秒单位）。
// 其余列返回空串；旧目录没有类型标记也不标。
func columnTypeHint(c model.MySQLAIColumn) string {
	t := strings.ToLower(strings.TrimSpace(c.Type))
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = t[:i] // int(11) -> int
	}
	if i := strings.IndexByte(t, ' '); i >= 0 {
		t = t[:i] // bigint unsigned -> bigint
	}
	switch t {
	case "date", "datetime", "timestamp", "time", "year":
		return "[" + t + "]"
	}
	if intFamily(t) != "" && looksTemporalColumn(c.Name, c.Note) {
		return "[int 时间戳]"
	}
	return ""
}

// intFamily 归一化整数列类型（去掉括号精度与 unsigned 等后缀），非整型返回空串：
// 与 looksTemporalColumn 一起判定 int 时间戳列（生成 SQL 时的类型标记用）。
func intFamily(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = t[:i]
	}
	if i := strings.IndexByte(t, ' '); i >= 0 {
		t = t[:i]
	}
	switch t {
	case "int", "bigint", "smallint", "mediumint", "tinyint":
		return t
	}
	return ""
}

// looksTemporalColumn 名字或说明带时间语义的整数列（Unix 时间戳的常见命名 / 注释）。
func looksTemporalColumn(name, note string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if strings.Contains(n, "time") || strings.HasSuffix(n, "_at") || strings.HasSuffix(n, "_date") ||
		n == "date" || n == "ts" || strings.HasSuffix(n, "_ts") {
		return true
	}
	return strings.Contains(note, "时间") || strings.Contains(note, "日期") || strings.Contains(note, "戳")
}
