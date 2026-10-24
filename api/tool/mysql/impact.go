// Package mysql 工具-MySQL：写操作执行前的影响分析（静态解析 + 按数据量分级）。
//
// 背景：确认弹窗只说「这段 SQL 属于 DDL」太笼统 —— 建一张空表与「给 500 万行的表
// 加字段」风险差了几个数量级。这里在 need_confirm 阶段补一层判断：
//
//	静态解析 —— 动作（新建表 / 加字段 / 加索引 / 删列 / 清表 …）、是否有 WHERE、
//	             CREATE TABLE … SELECT 这类隐含数据搬运的写法、ALTER 的多个子操作；
//	动态补充 —— 目标表当前行数 / 数据量 / 引擎 / 服务端版本（见 impact_facts.go）。
//
// 结论按「动作 × 数据量 × 该版本是否支持 INSTANT」分级，文案直接说清会锁多久、
// 建议怎么改，而不是笼统的「执行后不可回滚」。
package mysql

import (
	"fmt"
	"regexp"
	"strings"
)

// 影响等级：前端据此选弹窗配色与标题，severityRank 越大越严重。
const (
	impactInfo    = "info"    // 基本无影响（建空表、小表加字段）
	impactNotice  = "notice"  // 简单提醒（数据量不大，秒级完成）
	impactWarning = "warning" // 需要留意（可能阻塞写入 / 数据不可恢复）
	impactDanger  = "danger"  // 高风险（大表重建、全表更新、删表清表）
)

// 数据量阈值：同一动作按目标表行数分三档。
//
//	<  50 万 —— 简单提醒；
//	>= 50 万 —— 提示会阻塞写入、需要多久；
//	>= 100 万 —— 明确提示锁表 / 长时间不可写，给出在线变更工具建议。
//
// 两档都来自实际使用中的经验值；改动时同步前端无误（前端只认 severity，不复制阈值）。
const (
	rowsNoticeThreshold = 500_000
	rowsDangerThreshold = 1_000_000
)

var severityRank = map[string]int{
	impactInfo: 0, impactNotice: 1, impactWarning: 2, impactDanger: 3,
}

// 结构化动作：弹窗第一行用中文动作名，不同动作的文案与分级规则完全不同。
const (
	actCreateTable   = "create_table"
	actCreateIndex   = "create_index"
	actAddColumn     = "add_column"
	actAddIndex      = "add_index"
	actAddConstraint = "add_constraint"
	actDropColumn    = "drop_column"
	actDropIndex     = "drop_index"
	actModifyColumn  = "modify_column"
	actChangeColumn  = "change_column"
	actRename        = "rename"
	actRebuild       = "rebuild" // ENGINE= / CONVERT TO / FORCE / OPTIMIZE
	actAlterDefault  = "alter_default"
	actDropTable     = "drop_table"
	actTruncate      = "truncate"
	actUpdate        = "update"
	actDelete        = "delete"
	actInsert        = "insert"
	actOther         = "other"
)

var actionText = map[string]string{
	actCreateTable:   "新建表",
	actCreateIndex:   "新建索引",
	actAddColumn:     "新增字段",
	actAddIndex:      "新增索引",
	actAddConstraint: "新增约束",
	actDropColumn:    "删除字段",
	actDropIndex:     "删除索引",
	actModifyColumn:  "修改字段定义",
	actChangeColumn:  "重命名字段并改定义",
	actRename:        "重命名表",
	actRebuild:       "重建表",
	actAlterDefault:  "修改字段默认值",
	actDropTable:     "删除表",
	actTruncate:      "清空表",
	actUpdate:        "更新数据",
	actDelete:        "删除数据",
	actInsert:        "写入数据",
	actOther:         "未识别的语句",
}

// ImpactStatement 单条语句的影响分析（与 statements 下标一一对应）。
type ImpactStatement struct {
	Index       int      `json:"index"`
	Kind        string   `json:"kind"`
	Type        string   `json:"type"`
	Action      string   `json:"action"`
	ActionText  string   `json:"action_text"`
	Table       string   `json:"table"`
	Schema      string   `json:"schema"`
	Severity    string   `json:"severity"`
	Summary     string   `json:"summary"` // 一句话结论（弹窗主标题）
	Notes       []string `json:"notes"`   // 逐条影响说明
	Suggestion  string   `json:"suggestion"`
	Rows        int64    `json:"rows"`
	RowsExact   bool     `json:"rows_exact"` // true = COUNT(*) 精确值；false = 统计估算
	RowsKnown   bool     `json:"rows_known"` // 是否取到表信息（区分「0 行」与「不知道」）
	DataMB      float64  `json:"data_mb"`
	Engine      string   `json:"engine"`
	TableExists bool     `json:"table_exists"`
}

// Impact 整段 SQL 的影响分析结果。
type Impact struct {
	Severity   string            `json:"severity"`             // 取所有语句中最高的
	Headline   string            `json:"headline"`             // 最严重那条的结论
	FactNote   string            `json:"fact_note,omitempty"`  // 元信息读取失败 / 超时的原因
	Statements []ImpactStatement `json:"statements"`
}

// ---------------- 静态解析 ----------------

var (
	createTableRe = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:TEMPORARY\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([^\s(;]+)`)
	createIndexRe = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:UNIQUE\s+|FULLTEXT\s+|SPATIAL\s+)?INDEX\s+[^\s(;]+\s+(?:USING\s+\w+\s+)?ON\s+([^\s(;]+)`)
	alterTableRe  = regexp.MustCompile(`(?is)^\s*ALTER\s+(?:ONLINE\s+|OFFLINE\s+|IGNORE\s+)*TABLE\s+([^\s(;,]+)`)
	dropTableRe   = regexp.MustCompile(`(?is)^\s*DROP\s+(?:TEMPORARY\s+)?TABLE\s+(?:IF\s+EXISTS\s+)?([^\s(;,]+)`)
	dropIndexRe   = regexp.MustCompile(`(?is)^\s*DROP\s+INDEX\s+[^\s(;]+\s+ON\s+([^\s(;,]+)`)
	truncateRe    = regexp.MustCompile(`(?is)^\s*TRUNCATE\s+(?:TABLE\s+)?([^\s(;,]+)`)
	renameTableRe = regexp.MustCompile(`(?is)^\s*RENAME\s+TABLE\s+([^\s(;,]+)`)
	optimizeRe    = regexp.MustCompile(`(?is)^\s*(?:OPTIMIZE|REPAIR)\s+TABLE\s+([^\s(;,]+)`)
	updateRe      = regexp.MustCompile(`(?is)^\s*UPDATE\s+(?:LOW_PRIORITY\s+|IGNORE\s+)*([^\s(;,]+)`)
	deleteRe      = regexp.MustCompile(`(?is)^\s*DELETE\s+(?:LOW_PRIORITY\s+|QUICK\s+|IGNORE\s+)*FROM\s+([^\s(;,]+)`)
	insertRe      = regexp.MustCompile(`(?is)^\s*(?:INSERT|REPLACE)\s+(?:LOW_PRIORITY\s+|DELAYED\s+|HIGH_PRIORITY\s+|IGNORE\s+)*(?:INTO\s+)?([^\s(;,]+)`)
	whereRe       = regexp.MustCompile(`(?i)\bWHERE\b`)
	limitRe       = regexp.MustCompile(`(?i)\bLIMIT\s+\d`)
	copyAlgoRe    = regexp.MustCompile(`(?i)\bALGORITHM\s*=\s*COPY\b`)
	// 引号内容：判断 WHERE / SELECT 前先剥掉，避免字符串字面量里的关键词造成误判
	quotedRe = regexp.MustCompile("'(?:[^'\\\\]|\\\\.|'')*'|\"(?:[^\"\\\\]|\\\\.|\"\")*\"")
)

// stmtPlan 一条语句的静态解析结果（不含数据库现状）。
type stmtPlan struct {
	kind    string
	typ     string
	action  string
	table   string
	schema  string
	hasWhere bool
	hasLimit bool
	// CREATE TABLE … SELECT：建表同时搬运数据，耗时取决于源表
	createSelect bool
	ifNotExists  bool
	copyAlgo     bool     // 显式 ALGORITHM=COPY，一定重建
	subOps       []string // ALTER 内的多个子动作（中文名），按出现顺序去重
	subCount     int      // 有效子句数（去重前的真实条数，用于说明「一次改了几处」）
}

// parseStmtPlan 静态解析一条语句。不依赖数据库，连不上库也能给出动作与风险。
func parseStmtPlan(raw string, info statementInfo) stmtPlan {
	p := stmtPlan{kind: info.Kind, typ: info.Type, action: actOther}
	s := strings.TrimSpace(raw)
	u := strings.ToUpper(s)
	// 关键词判断前先剥掉字符串内容：WHERE 出现在值里（如 status='WHERE'）不该算条件
	bare := strings.ToUpper(quotedRe.ReplaceAllString(s, "''"))
	p.hasWhere = whereRe.MatchString(bare)
	p.hasLimit = limitRe.MatchString(bare)
	p.copyAlgo = copyAlgoRe.MatchString(bare)

	switch info.Kind {
	case "CREATE":
		if m := createTableRe.FindStringSubmatch(s); m != nil {
			p.action = actCreateTable
			p.schema, p.table = splitQualified(m[1])
			p.ifNotExists = strings.Contains(u, "IF NOT EXISTS")
			// 建表语句里出现 SELECT，说明是 CREATE TABLE … SELECT
			p.createSelect = strings.Contains(bare, "SELECT")
			return p
		}
		if m := createIndexRe.FindStringSubmatch(s); m != nil {
			p.action = actCreateIndex
			p.schema, p.table = splitQualified(m[1])
			return p
		}
	case "ALTER":
		if m := alterTableRe.FindStringSubmatch(s); m != nil {
			p.schema, p.table = splitQualified(m[1])
			p.action = actOther
			for _, clause := range alterClauses(s) {
				act := classifyAlterClause(clause)
				if act == actOther {
					continue // ALGORITHM= / LOCK= 这类修饰子句不算动作
				}
				p.subCount++
				if p.action == actOther {
					p.action = act
				}
				if txt := actionText[act]; txt != "" && !containsStr(p.subOps, txt) {
					p.subOps = append(p.subOps, txt)
				}
			}
			if p.action == actOther {
				p.action = actRebuild // 认不出的 ALTER 一律按重建表评估（最保守）
				p.subOps = append(p.subOps, "未知子操作")
			}
			return p
		}
	case "DROP":
		if m := dropTableRe.FindStringSubmatch(s); m != nil {
			p.action = actDropTable
			p.schema, p.table = splitQualified(m[1])
			return p
		}
		if m := dropIndexRe.FindStringSubmatch(s); m != nil {
			p.action = actDropIndex
			p.schema, p.table = splitQualified(m[1])
			return p
		}
	case "TRUNCATE":
		if m := truncateRe.FindStringSubmatch(s); m != nil {
			p.action = actTruncate
			p.schema, p.table = splitQualified(m[1])
			return p
		}
	case "RENAME":
		if m := renameTableRe.FindStringSubmatch(s); m != nil {
			p.action = actRename
			p.schema, p.table = splitQualified(m[1])
			return p
		}
	case "OPTIMIZE", "REPAIR":
		if m := optimizeRe.FindStringSubmatch(s); m != nil {
			p.action = actRebuild
			p.schema, p.table = splitQualified(m[1])
			return p
		}
	case "UPDATE":
		p.action = actUpdate
		if m := updateRe.FindStringSubmatch(s); m != nil {
			p.schema, p.table = splitQualified(m[1])
		}
		return p
	case "DELETE":
		p.action = actDelete
		if m := deleteRe.FindStringSubmatch(s); m != nil {
			p.schema, p.table = splitQualified(m[1])
		}
		return p
	case "INSERT", "REPLACE":
		p.action = actInsert
		if m := insertRe.FindStringSubmatch(s); m != nil {
			p.schema, p.table = splitQualified(m[1])
		}
		return p
	}
	return p
}

// alterClauses 取 ALTER TABLE <name> 之后的子句，按顶层逗号切开。
// 括号内的逗号（索引列列表、枚举值）不是分隔符，切错会把一个子操作拆成两条。
func alterClauses(s string) []string {
	loc := alterTableRe.FindStringIndex(s)
	if loc == nil {
		return nil
	}
	return splitTopLevel(s[loc[1]:], ',')
}

// splitTopLevel 按 sep 切分，跳过括号内与引号内的分隔符。
func splitTopLevel(s string, sep rune) []string {
	var out []string
	var buf strings.Builder
	depth := 0
	var quote rune
	for _, r := range s {
		if quote != 0 {
			buf.WriteRune(r)
			if r == quote {
				quote = 0
			}
			continue
		}
		switch r {
		case '\'', '"', '`':
			quote = r
			buf.WriteRune(r)
		case '(':
			depth++
			buf.WriteRune(r)
		case ')':
			if depth > 0 {
				depth--
			}
			buf.WriteRune(r)
		case sep:
			if depth == 0 {
				if t := strings.TrimSpace(buf.String()); t != "" {
					out = append(out, t)
				}
				buf.Reset()
				continue
			}
			buf.WriteRune(r)
		default:
			buf.WriteRune(r)
		}
	}
	if t := strings.TrimSpace(buf.String()); t != "" {
		out = append(out, t)
	}
	return out
}

// classifyAlterClause 判定单个 ALTER 子句的动作。
// 判定顺序有讲究：DROP INDEX 必须先于 DROP COLUMN（两者都以 DROP 开头）。
func classifyAlterClause(clause string) string {
	u := strings.ToUpper(strings.TrimSpace(clause))
	u = strings.Join(strings.Fields(u), " ")
	switch {
	case u == "":
		return actOther
	case strings.HasPrefix(u, "ADD"):
		rest := strings.TrimSpace(u[3:])
		switch {
		case strings.HasPrefix(rest, "COLUMN"):
			return actAddColumn // 即使带了索引也按加字段算（列才是主体）
		case hasAnyPrefix(rest, "INDEX", "KEY", "UNIQUE", "PRIMARY", "FULLTEXT", "SPATIAL"):
			return actAddIndex
		case hasAnyPrefix(rest, "CONSTRAINT", "FOREIGN", "CHECK"):
			return actAddConstraint
		case strings.HasPrefix(rest, "PARTITION"):
			return actOther
		default:
			return actAddColumn // ADD <col> <type>：COLUMN 可省略
		}
	case strings.HasPrefix(u, "DROP"):
		rest := strings.TrimSpace(u[4:])
		switch {
		case strings.HasPrefix(rest, "INDEX"), strings.HasPrefix(rest, "KEY"):
			return actDropIndex
		case strings.HasPrefix(rest, "FOREIGN"), strings.HasPrefix(rest, "CHECK"), strings.HasPrefix(rest, "CONSTRAINT"):
			return actDropIndex
		case strings.HasPrefix(rest, "PARTITION"):
			return actOther
		default:
			return actDropColumn // DROP [COLUMN] col
		}
	case strings.HasPrefix(u, "MODIFY"):
		return actModifyColumn
	case strings.HasPrefix(u, "CHANGE"):
		return actChangeColumn
	case strings.HasPrefix(u, "ALTER"):
		return actAlterDefault
	case strings.HasPrefix(u, "RENAME"):
		return actRename
	case strings.HasPrefix(u, "CONVERT"), strings.HasPrefix(u, "ENGINE"), strings.HasPrefix(u, "FORCE"),
		strings.HasPrefix(u, "DEFAULT CHARACTER SET"), strings.HasPrefix(u, "CHARACTER SET"),
		strings.HasPrefix(u, "COLLATE"), strings.HasPrefix(u, "ROW_FORMAT"):
		// ROW_FORMAT / 字符集在 8.0 多数是元数据操作，但改动引擎一定重建；统一按重建评估
		if strings.HasPrefix(u, "ENGINE") || strings.HasPrefix(u, "CONVERT") {
			return actRebuild
		}
		return actAlterDefault
	}
	return actOther
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// splitQualified 解析 `db`.`table` / db.table / `table` / table。
func splitQualified(ref string) (schema, table string) {
	t := strings.TrimSpace(ref)
	t = strings.Trim(t, ",;")
	var parts []string
	var buf strings.Builder
	inTick := false
	for _, r := range t {
		switch {
		case r == '`':
			inTick = !inTick
		case r == '.' && !inTick:
			parts = append(parts, buf.String())
			buf.Reset()
		default:
			buf.WriteRune(r)
		}
	}
	parts = append(parts, buf.String())
	switch len(parts) {
	case 0:
		return "", ""
	case 1:
		return "", strings.TrimSpace(parts[0])
	default:
		return strings.TrimSpace(parts[len(parts)-2]), strings.TrimSpace(parts[len(parts)-1])
	}
}

// ---------------- 分级与文案 ----------------

// gradePlan 把静态解析 + 表现状 + 服务端版本合成为一条影响结论。
func gradePlan(p stmtPlan, st tableStat, ver serverVersion) ImpactStatement {
	s := ImpactStatement{
		Kind: p.kind, Type: p.typ, Action: p.action,
		ActionText: actionText[p.action], Table: p.table, Schema: p.schema,
		Severity: impactInfo, Notes: []string{},
	}
	if p.table != "" && st.known {
		s.Rows, s.RowsExact, s.RowsKnown = st.rows, st.exact, true
		s.DataMB, s.Engine, s.TableExists = st.dataMB, st.engine, st.exists
	}
	// 目标表查不到：多半是表名 / 库名写错，或账号没有 information_schema 权限。
	// 这类提示比「不可回滚」有用得多 —— 直接告诉使用者这条大概率跑不起来。
	if p.table != "" && st.known && !st.exists && p.action != actCreateTable {
		s.Severity = impactWarning
		s.Summary = "目标表 `" + p.table + "` 在当前库中不存在（或当前账号看不到它）"
		s.Notes = append(s.Notes, "执行大概率会直接报错，请先确认库名 / 表名是否写错")
		return s
	}
	if p.subCount > 1 {
		s.Notes = append(s.Notes, "这条 ALTER 同时包含 "+itoa(p.subCount)+" 处改动（"+
			strings.Join(p.subOps, "、")+"），MySQL 会合并成一次表重建，耗时按最重的那个算")
	}

	switch p.action {
	case actCreateTable:
		if p.createSelect {
			s.Severity = impactWarning
			s.Summary = "CREATE TABLE … SELECT 会边建表边复制源表数据，耗时与源表数据量正相关"
			s.Notes = append(s.Notes, "复制期间对源表持有共享锁（取决于隔离级别），大表上会长时间阻塞写入")
			s.Suggestion = "先建空表，再用分批 INSERT … SELECT 灌数据，避免长事务"
		} else {
			s.Severity = impactInfo
			s.Summary = "新建表，不读写任何已有数据，执行耗时与数据量无关"
			if !p.ifNotExists {
				s.Notes = append(s.Notes, "未加 IF NOT EXISTS：同名表已存在时整条语句会直接报错")
			}
			s.Notes = append(s.Notes, "对现网其它表没有任何影响")
		}

	case actAddColumn:
		// 8.0.12+ / MariaDB 10.3+ 的 INSTANT 加列只改元数据；显式 COPY 一定重建
		instant := ver.instantAddColumn() && !p.copyAlgo
		applyRebuildRisk(&s, st, "新增字段", instant, ver)

	case actModifyColumn:
		applyRebuildRisk(&s, st, "修改字段定义（类型 / 长度 / 字符集）", false, ver)
		s.Notes = append(s.Notes, "若把字段改短，超长的数据会被截断，且无法恢复")

	case actChangeColumn:
		applyRebuildRisk(&s, st, "重命名字段并修改定义", false, ver)
		s.Notes = append(s.Notes, "旧列名在变更后立即失效，依赖它的应用代码 / 视图 / 触发器需同步调整")

	case actRebuild:
		applyRebuildRisk(&s, st, "重建表（改引擎 / 字符集 / OPTIMIZE）", false, ver)

	case actAddIndex, actCreateIndex:
		gradeIndex(&s, st)

	case actAddConstraint:
		s.Severity = impactWarning
		s.Summary = "新增约束（外键 / CHECK）：会对现有数据做全表校验"
		s.Notes = append(s.Notes, "已有数据不满足约束时，整条语句会失败并回滚")
		s.Suggestion = "先用 SELECT 找出不满足约束的行，清理后再加约束"

	case actDropColumn:
		s.Severity = impactWarning
		s.Summary = "删除字段：该列数据会被永久丢弃，执行后无法回滚"
		if ver.instantDropColumn() {
			s.Notes = append(s.Notes, "当前服务端支持 INSTANT 删列，操作本身是秒级")
		} else {
			s.Notes = append(s.Notes, "该版本删列需要重建整表，期间表不可写，耗时与数据量正相关")
		}
		s.Notes = append(s.Notes, "删除后磁盘空间不会立即释放，需要 OPTIMIZE TABLE 才能回收")
		s.Suggestion = "先备份该列（如建一张只含主键与该列的备份表），确认无业务依赖再删"
		if st.known && st.rows >= rowsDangerThreshold {
			s.Severity = impactWarning
			s.Notes = append(s.Notes, "表 "+rowsText(st)+"，后续 OPTIMIZE 回收空间要按大表规划时间窗口")
		}

	case actDropIndex:
		s.Severity = impactNotice
		s.Summary = "删除索引：只影响查询性能，不动数据"
		s.Notes = append(s.Notes, "依赖该索引的查询会退化为全表扫描；唯一索引被删后唯一性不再受约束")
		if st.known && st.rows >= rowsNoticeThreshold {
			s.Severity = impactWarning
			s.Notes = append(s.Notes, "表 "+rowsText(st)+"，索引缺失后相关查询可能拖慢整个实例")
			s.Suggestion = "先用 EXPLAIN 确认没有查询依赖它；不确定时先观察慢日志再删"
		}

	case actDropTable:
		s.Severity = impactDanger
		s.Summary = "DROP TABLE 会删除表结构与全部数据，执行后无法回滚"
		// 行数与体积已由弹窗的元信息行展示，这里不重复；只在取不到规模时提醒自行确认
		if !st.known {
			s.Notes = append(s.Notes, "未能读取表规模，执行前请自行确认这张表的分量")
		}
		s.Notes = append(s.Notes, "同库中引用它的视图 / 触发器会失效")
		s.Suggestion = "不确定时先 RENAME TABLE 成 xxx_bak_日期，观察一段时间再删"

	case actTruncate:
		s.Severity = impactDanger
		s.Summary = "TRUNCATE 清空整表，执行后无法回滚（比 DELETE 快，但不能带 WHERE）"
		s.Notes = append(s.Notes, "自增计数器会被重置；DELETE 触发器不会触发")
		s.Suggestion = "先确认这张表可以清空；需要保留部分数据时改用 DELETE … WHERE"

	case actRename:
		s.Severity = impactNotice
		s.Summary = "重命名表：只改元数据，不动数据本身"
		s.Notes = append(s.Notes, "应用里写死的旧表名会立即失效；改名期间该表短暂不可访问")

	case actAlterDefault:
		s.Severity = impactInfo
		s.Summary = "只修改字段默认值 / 表选项，属于元数据变更"
		s.Notes = append(s.Notes, "不影响已有行（仅对之后新插入的行生效）")

	case actUpdate, actDelete:
		gradeDML(&s, p, st)

	case actInsert:
		s.Severity = impactInfo
		s.Summary = "写入数据，不改变表结构"
		s.Notes = append(s.Notes, "行数越多耗时越长；大批量写入建议分批提交，避免长事务与主从延迟")
		if p.hasWhere {
			s.Notes = append(s.Notes, "语句带 WHERE 条件时只会写入命中的行（如 INSERT … SELECT）")
		}

	default:
		s.Severity = impactWarning
		s.Summary = "未能识别这条语句的影响范围，按最严格方式处理"
		s.Notes = append(s.Notes, "可能是存储过程 / 权限 / 分区 / 复制相关语句，请自行确认副作用")
		s.Suggestion = "不确定时先在同库的从库或测试库执行一遍"
	}
	return s
}

// applyRebuildRisk 需要重建表的动作：按数据量给三档，instant 为真时降到元数据级。
func applyRebuildRisk(s *ImpactStatement, st tableStat, verb string, instant bool, ver serverVersion) {
	if instant {
		s.Severity = impactInfo
		s.Summary = verb + "：当前服务端（" + ver.short() + "）支持 INSTANT 算法，只改元数据，与表数据量基本无关（通常秒级）"
		// 大表上即便这次是秒级，也要点一句：它是大表这件事本身决定了后续任何
		// 非 INSTANT 变更（改字段定义、加索引）都会很慢，避免养成「大表随便改」的习惯。
		if st.known && st.rows >= rowsDangerThreshold {
			s.Severity = impactNotice
			s.Summary = verb + "：表 `" + s.Table + "` " + rowsText(st) +
				"，当前服务端支持 INSTANT 算法，本次只改元数据（秒级）；但这张表已是大表，后续改字段定义 / 加索引会很慢"
			s.Notes = append(s.Notes, "大表上的非 INSTANT 变更会锁写，建议以后统一走在线变更工具")
		}
		s.Notes = append(s.Notes, "不满足 INSTANT 条件时会自动退化为重建整表：指定 ALGORITHM=COPY、或列位置 / 默认值表达式受限")
		return
	}
	if !st.known {
		s.Severity = impactNotice
		s.Summary = verb + "：未能读取目标表的数据量，无法判断耗时"
		s.Notes = append(s.Notes, "该操作在多数版本上会重建整表；大表请按高风险处理，先确认表规模")
		s.Suggestion = "先看表详情或 COUNT(*) 确认数据量；百万行以上建议用 gh-ost / pt-online-schema-change"
		return
	}
	rows := rowsText(st)
	switch {
	case st.rows >= rowsDangerThreshold:
		s.Severity = impactDanger
		s.Summary = fmt.Sprintf("%s：表 `%s` %s，需要重建整表，执行期间该表不可写", verb, s.Table, rows)
		s.Notes = append(s.Notes,
			"重建 = 建临时表 + 逐行拷贝 + 原子改名：数据量越大耗时越长，拷贝期间写入被阻塞（表锁 / 元数据锁）",
			"需要额外磁盘空间存放临时表（约等于表数据大小），空间不足会直接失败",
			"主从架构下，从库要重放完这条 DDL 才继续追日志，会造成秒级到分钟级延迟",
			"一旦开始，取消也要等回滚；中途强制结束可能残留临时表")
		s.Suggestion = "改用 gh-ost / pt-online-schema-change 做在线变更；或安排在低峰期，并先在影子表上试跑计时"
	case st.rows >= rowsNoticeThreshold:
		s.Severity = impactWarning
		s.Summary = fmt.Sprintf("%s：表 `%s` %s，需要重建整表，预计几十秒到数分钟，期间写入被阻塞", verb, s.Table, rows)
		s.Notes = append(s.Notes,
			"需要额外磁盘空间存放临时表",
			"业务高峰执行会造成明显的写入抖动与主从延迟")
		s.Suggestion = "避开业务高峰；若不能停写，改用在线变更工具"
	default:
		s.Severity = impactNotice
		s.Summary = fmt.Sprintf("%s：表 `%s` %s，数据量不大，重建预计在数秒内完成", verb, s.Table, rows)
		s.Notes = append(s.Notes, "重建期间该表不可写，影响时间与数据量成正比")
	}
}

// gradeIndex 建索引：不锁读写（ONLINE），但大表 IO 压力大、耗时长。
func gradeIndex(s *ImpactStatement, st tableStat) {
	s.Notes = append(s.Notes, "InnoDB 默认走 ONLINE 模式（ALGORITHM=INPLACE），允许并发读写，但会持续占用 IO 与 CPU")
	s.Notes = append(s.Notes, "索引类型不支持 ONLINE 时会退化为 COPY 模式，期间表不可写")
	if !st.known {
		s.Severity = impactNotice
		s.Summary = "新建索引：未能读取表数据量，无法判断耗时"
		return
	}
	rows := rowsText(st)
	switch {
	case st.rows >= rowsDangerThreshold:
		s.Severity = impactWarning
		s.Summary = fmt.Sprintf("新建索引：表 `%s` %s，需要扫描全表构建索引，IO 压力大、耗时较长", s.Table, rows)
		s.Notes = append(s.Notes, "额外占用磁盘空间（约等于索引列的数据量）")
		s.Suggestion = "低峰期执行，并确认没有功能重复的索引"
	case st.rows >= rowsNoticeThreshold:
		s.Severity = impactNotice
		s.Summary = fmt.Sprintf("新建索引：表 `%s` %s，构建期间会占用较多 IO，预计几秒到几十秒", s.Table, rows)
	default:
		s.Severity = impactInfo
		s.Summary = fmt.Sprintf("新建索引：表 `%s` %s，数据量不大，预计秒级完成", s.Table, rows)
	}
}

// gradeDML UPDATE / DELETE：无 WHERE 是全表操作，有 WHERE 也要看规模。
func gradeDML(s *ImpactStatement, p stmtPlan, st tableStat) {
	verb := "UPDATE"
	if p.action == actDelete {
		verb = "DELETE"
	}
	if !p.hasWhere {
		s.Severity = impactDanger
		s.Summary = verb + " 没有 WHERE 条件，会作用于表里的每一行"
		if st.known && st.exists {
			s.Notes = append(s.Notes, "当前表 "+rowsText(st)+"，意味着"+
				map[string]string{actUpdate: "更新", actDelete: "删除"}[p.action]+"全部这些行")
		}
		s.Notes = append(s.Notes, "自动提交模式下执行即生效；即使开了事务，大事务回滚也要等同样长的时间")
		s.Suggestion = "先补 WHERE 缩小范围；确实要全表操作时改成分批（LIMIT + 循环提交）"
		return
	}
	if p.hasLimit {
		s.Severity = impactNotice
		s.Summary = verb + " 命中的行会按 LIMIT 截断，单次影响行数有上限"
	} else {
		s.Severity = impactWarning
		s.Summary = verb + " 会修改满足 WHERE 条件的行，具体行数需要执行才能确定"
	}
	s.Notes = append(s.Notes, "WHERE 是否命中索引决定扫描量与加锁范围：没有合适索引会全表扫描并逐行加锁")
	if st.known && st.rows >= rowsDangerThreshold {
		s.Notes = append(s.Notes, "表 "+rowsText(st)+"，一次改太多行会产生大事务（undo 膨胀、主从延迟）")
		s.Suggestion = "先用同样的 WHERE 跑 SELECT COUNT(*) 看规模；大表建议按主键分批提交"
	} else {
		s.Suggestion = "先用同样的 WHERE 跑 SELECT COUNT(*) 确认影响行数"
	}
}

// ---------------- 文案辅助 ----------------

// rowsText 行数文案，自带「约」前缀（调用处直接嵌进句子，不要再写一次「约」）。
// 「是否估算」只在这里以「约」体现，不写「（统计估算）」：弹窗元信息行已经标了，
// 每句结论再带一次会把摘要撑成三行，反而看不清重点。
func rowsText(st tableStat) string {
	n := st.rows
	prefix := ""
	if !st.exact {
		prefix = "约 "
	}
	switch {
	case n >= 100_000_000:
		return prefix + fmt.Sprintf("%.1f 亿行", float64(n)/1e8)
	case n >= 10_000:
		return prefix + fmt.Sprintf("%.1f 万行", float64(n)/1e4)
	default:
		return prefix + fmt.Sprintf("%d 行", n)
	}
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }
