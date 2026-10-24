// Package mysql 工具-MySQL：影响分析所需的「数据库现状」（表规模 / 服务端版本）。
//
// 这里的查询全部只读且带 3 秒上限：分析只是确认弹窗的附加信息，
// 任何失败（连不上、没权限、超时）都降级成「未取到」，绝不影响执行本身。
package mysql

import (
	"context"
	"database/sql"
	"regexp"
	"strconv"
	"strings"
	"time"

	"infra-ops/model"
)

const (
	impactFactTimeout = 3 * time.Second
	// 估算行数不超过这个值时才用 COUNT(*) 取精确值：百万级 COUNT 仍是百毫秒级，
	// 再大就不值得为了弹窗上的精度多扫一遍表。
	rowsExactLimit = 2_000_000
)

// tableRef 一次查询要读统计的目标表。
type tableRef struct {
	schema string
	table  string
}

// tableStat 表在 information_schema 里的现状。
type tableStat struct {
	known  bool // 是否真的查到了（区分「0 行」与「不知道」）
	exists bool
	rows   int64
	exact  bool // COUNT(*) 精确值；false = TABLE_ROWS 统计估算
	dataMB float64
	engine string
}

// serverVersion 服务端版本：决定加列 / 删列能否走 INSTANT。
type serverVersion struct {
	raw   string
	major int
	minor int
	patch int
	maria bool
}

func (v serverVersion) short() string {
	if v.raw == "" {
		return "服务端"
	}
	return v.raw
}

// instantAddColumn MySQL 8.0.12+ / MariaDB 10.3+ 支持 INSTANT 加列（只改元数据）。
func (v serverVersion) instantAddColumn() bool {
	if v.major == 0 {
		return false
	}
	if v.maria {
		return v.major > 10 || (v.major == 10 && v.minor >= 3)
	}
	if v.major != 8 {
		return v.major > 8
	}
	return v.minor > 0 || v.patch >= 12
}

// instantDropColumn MySQL 8.0.29+ 支持 INSTANT 删列；MariaDB 无对应能力。
func (v serverVersion) instantDropColumn() bool {
	if v.maria || v.major == 0 {
		return false
	}
	if v.major > 8 {
		return true
	}
	return v.major == 8 && (v.minor > 0 || v.patch >= 29)
}

var versionRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

func parseVersion(raw string) serverVersion {
	v := serverVersion{raw: strings.TrimSpace(raw)}
	v.maria = strings.Contains(strings.ToUpper(raw), "MARIADB")
	m := versionRe.FindStringSubmatch(raw)
	if m == nil {
		return v
	}
	v.major, _ = strconv.Atoi(m[1])
	v.minor, _ = strconv.Atoi(m[2])
	v.patch, _ = strconv.Atoi(m[3])
	return v
}

// ---------------- 入口 ----------------

// analyzeImpact 对整段待执行 SQL 做影响分析。
// stmts 与 an.Statements 一一对应（analyzeSQL 的保证），故按下标配对。
func (h *Handler) analyzeImpact(conn *model.MySQLConn, schema string, stmts []string, an sqlAnalysis) Impact {
	plans := make([]stmtPlan, 0, len(stmts))
	for i, raw := range stmts {
		info := statementInfo{Type: sqlOther}
		if i < len(an.Statements) {
			info = an.Statements[i]
		}
		p := parseStmtPlan(raw, info)
		if p.schema == "" {
			p.schema = schema
		}
		if p.schema == "" {
			p.schema = conn.DefaultSchema
		}
		plans = append(plans, p)
	}

	stats, ver, note := h.collectFacts(conn, schema, plans)
	im := buildImpact(plans, stats, ver)
	im.FactNote = note
	return im
}

// buildImpact 纯函数：静态解析 + 表现状 → 结论。与数据库无关，便于单测。
func buildImpact(plans []stmtPlan, stats map[string]tableStat, ver serverVersion) Impact {
	im := Impact{Severity: impactInfo, Statements: make([]ImpactStatement, 0, len(plans))}
	for i, p := range plans {
		st := tableStat{}
		if p.table != "" {
			if v, ok := stats[statKey(p.schema, p.table)]; ok {
				st = v
			}
		}
		s := gradePlan(p, st, ver)
		s.Index = i + 1
		im.Statements = append(im.Statements, s)
		if severityRank[s.Severity] > severityRank[im.Severity] {
			im.Severity = s.Severity
			im.Headline = s.Summary
		}
	}
	if im.Headline == "" {
		if len(im.Statements) > 0 {
			im.Headline = im.Statements[0].Summary
		} else {
			im.Headline = "未能分析这段 SQL 的影响"
		}
	}
	return im
}

// collectFacts 打开一次短会话读取表规模与版本。
// 会话建立本身（尤其走 SSH 隧道）可能比 3 秒还慢，故放 goroutine 里等：
// 超时就用静态结论，goroutine 自己按上下文超时收尾并关闭连接。
func (h *Handler) collectFacts(conn *model.MySQLConn, defaultSchema string, plans []stmtPlan) (map[string]tableStat, serverVersion, string) {
	refs := map[string]tableRef{}
	for _, p := range plans {
		if p.table == "" || p.action == actCreateTable || p.schema == "" {
			continue // 建表目标是新表，查了也没有行数
		}
		refs[statKey(p.schema, p.table)] = tableRef{schema: p.schema, table: p.table}
	}
	empty := map[string]tableStat{}
	if len(refs) == 0 {
		return empty, serverVersion{}, ""
	}

	type factResult struct {
		stats map[string]tableStat
		ver   serverVersion
		note  string
	}
	ch := make(chan factResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), impactFactTimeout)
		defer cancel()
		sess, err := h.openForSchema(conn, defaultSchema)
		if err != nil {
			ch <- factResult{note: "未能连接数据库读取表规模：" + err.Error()}
			return
		}
		defer sess.Close()
		res := factResult{stats: map[string]tableStat{}, ver: readServerVersion(ctx, sess.db)}
		for key, ref := range refs {
			st, err := loadTableStat(ctx, sess.db, ref)
			if err != nil {
				if res.note == "" {
					res.note = "读取表规模失败：" + err.Error()
				}
				continue
			}
			res.stats[key] = st
		}
		ch <- res
	}()

	timer := time.NewTimer(impactFactTimeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		if r.stats == nil {
			r.stats = empty
		}
		return r.stats, r.ver, r.note
	case <-timer.C:
		return empty, serverVersion{}, "读取表规模超时（不影响执行，仅少了数据量判断）"
	}
}

const impactTableStatSQL = `SELECT IFNULL(ENGINE,''), IFNULL(TABLE_ROWS,0),
	IFNULL(DATA_LENGTH,0), IFNULL(INDEX_LENGTH,0)
	FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?`

// loadTableStat 读单表统计。表不存在时返回 known=true / exists=false：
// 「表名写错了」本身就是最有用的提示之一。
func loadTableStat(ctx context.Context, db *sql.DB, ref tableRef) (tableStat, error) {
	st := tableStat{known: true}
	var rows, dataLen, idxLen int64
	var engine string
	err := db.QueryRowContext(ctx, impactTableStatSQL, ref.schema, ref.table).
		Scan(&engine, &rows, &dataLen, &idxLen)
	if err == sql.ErrNoRows {
		return st, nil
	}
	if err != nil {
		return tableStat{}, err
	}
	st.exists = true
	st.engine = engine
	st.dataMB = float64(dataLen+idxLen) / (1 << 20)
	st.rows = rows

	// InnoDB 的 TABLE_ROWS 是采样估算（大表可能差 30% 以上），而 50 万 / 100 万两档
	// 正好卡在容错边界上。估算值在阈值附近时才值得多跑一次 COUNT(*)；
	// 明显很大的表直接尊重算值，不为弹窗上的精度再扫一遍。
	if rows <= rowsExactLimit {
		q := "SELECT COUNT(*) FROM " + quoteIdent(ref.schema) + "." + quoteIdent(ref.table)
		var n int64
		if err := db.QueryRowContext(ctx, q).Scan(&n); err == nil {
			st.rows, st.exact = n, true
		}
	}
	return st, nil
}

func readServerVersion(ctx context.Context, db *sql.DB) serverVersion {
	var v string
	if err := db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&v); err != nil {
		return serverVersion{}
	}
	return parseVersion(v)
}

func statKey(schema, table string) string {
	return strings.ToLower(schema + "." + table)
}
