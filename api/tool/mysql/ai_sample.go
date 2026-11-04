// ai_sample.go 「允许采样」：在用户显式授权下读极少量数据行，让模型看清取值形态。
//
// 为什么默认不读：目录构建只依赖表 / 字段注释（见 ai_catalog.go 文件头），生成 SQL 只用目录文本，
// 生产库上「顺手读几行」就是一个数据外泄面。所以采样做成一次性开关：
// 前端打开 → 本次请求带 allow_sample → 用完前端立刻关掉；后端每次生成都必须重新拿到这个授权。
//
// 采样边界全部写死在代码里，不接受前端传参：
//   - 每张表最多 aiSampleRows 行（≤10）
//   - 单次生成最多采样 aiSampleTableMax 张表、总行数不超过 aiSampleRowMax
//   - 单元格截断到 aiSampleCellMax 个字符，换行 / 制表压成空格
//   - 语句由代码拼装，库表名来自 information_schema，标识符统一反引号转义
package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"infra-ops/model"
)

const (
	aiSampleRows         = 10               // 每表最多采样行数（用户口径：采样数据不超过 10 条）
	aiSampleTableMax     = 8                // 单次生成最多采样几张表（控制建连耗时与上下文体积）
	aiSampleRowMax       = 60               // 单次生成采样行数总上限
	aiSampleCellMax      = 40               // 单元格字符上限
	aiSampleTimeout      = 3 * time.Second  // 生成 SQL 时的采样预算：只影响首字延迟
	catalogSampleTimeout = 10 * time.Second // 目录生成按批采，表多，给宽一点
)

// sampleTable 取一张表的样例行，每行渲染成 "col=val, col=val"。
// 出错一律返回已取到的部分（采样是锦上添花，不能因为它让生成失败）。
func sampleTable(ctx context.Context, db *sql.DB, schema, table string, limit int) []string {
	if limit <= 0 || limit > aiSampleRows {
		limit = aiSampleRows
	}
	//nolint:gosec // 标识符已转义，limit 是常量上界内的整数
	q := fmt.Sprintf("SELECT * FROM %s.%s LIMIT %d", quoteIdent(schema), quoteIdent(table), limit)
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil
	}
	out := make([]string, 0, limit)
	for rows.Next() {
		vals := make([]sql.RawBytes, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			break
		}
		var b strings.Builder
		for i, c := range cols {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(c)
			b.WriteByte('=')
			if vals[i] == nil {
				b.WriteString("NULL")
				continue
			}
			b.WriteString(sanitizeCell(string(vals[i])))
		}
		out = append(out, b.String())
	}
	return out
}

// sanitizeCell 单元格清洗：空白折叠 + 截断，避免一行长文本或换行把提示词结构打乱。
func sanitizeCell(v string) string {
	v = strings.ReplaceAll(v, "\r", " ")
	v = strings.ReplaceAll(v, "\n", " ")
	v = strings.ReplaceAll(v, "\t", " ")
	v = strings.TrimSpace(v)
	if v == "" {
		return "''"
	}
	return truncateRunes(v, aiSampleCellMax)
}

// sampleTarget 一张待采样的表。
type sampleTarget struct {
	Schema string
	Table  string
}

// sampleOrder 固定顺序：提示词内容稳定，模型输出才稳定（也方便对比两次生成的差异）。
func sampleOrder(targets []sampleTarget) []sampleTarget {
	out := append([]sampleTarget(nil), targets...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Schema != out[j].Schema {
			return out[i].Schema < out[j].Schema
		}
		return out[i].Table < out[j].Table
	})
	if len(out) > aiSampleTableMax {
		out = out[:aiSampleTableMax]
	}
	return out
}

// collectSamples 按目标表采样，返回「库 → 表 → 样例行」。连接由调用方给（已指向目标库）。
// 总行数受 aiSampleRowMax 约束：用完就停，后面的表不再采。
func collectSamples(ctx context.Context, db *sql.DB, targets []sampleTarget) map[string]map[string][]string {
	out := map[string]map[string][]string{}
	rowsLeft := aiSampleRowMax
	for _, t := range sampleOrder(targets) {
		if rowsLeft <= 0 || ctx.Err() != nil {
			break
		}
		limit := aiSampleRows
		if limit > rowsLeft {
			limit = rowsLeft
		}
		lines := sampleTable(ctx, db, t.Schema, t.Table, limit)
		if len(lines) == 0 {
			continue
		}
		rowsLeft -= len(lines)
		if out[t.Schema] == nil {
			out[t.Schema] = map[string][]string{}
		}
		out[t.Schema][t.Table] = lines
	}
	return out
}

// samplePrompt 把采样结果渲染成提示词段落；没有采到任何数据时返回空串（调用方据此不加这一段）。
//
// 措辞很关键：样例是「取值长什么样」的证据，不是事实全集。明确禁止模型据此编造数据或
// 把样例值当过滤条件，否则生成的 WHERE 很容易写成 `status='PAID'` 这种以偏概全的条件。
func samplePrompt(groups map[string]map[string][]string) string {
	if len(groups) == 0 {
		return ""
	}
	schemas := make([]string, 0, len(groups))
	for s := range groups {
		schemas = append(schemas, s)
	}
	sort.Strings(schemas)

	var b strings.Builder
	b.WriteString("抽样数据（每表最多 ")
	b.WriteString(fmt.Sprint(aiSampleRows))
	b.WriteString(" 行，仅用于判断字段的取值格式与取值范围；不要据此编造数据，也不要把样例值直接当作过滤条件）：\n")
	for _, s := range schemas {
		tables := make([]string, 0, len(groups[s]))
		for t := range groups[s] {
			tables = append(tables, t)
		}
		sort.Strings(tables)
		for _, t := range tables {
			b.WriteString("表 ")
			b.WriteString(quoteIdent(s))
			b.WriteByte('.')
			b.WriteString(quoteIdent(t))
			b.WriteString("：\n")
			for _, line := range groups[s][t] {
				b.WriteString("  ")
				b.WriteString(line)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

// sampleForSQL 生成 SQL 前对将要送进上下文的表采样。
// 复用一条会话（DefaultSchema 指向当前库），跨库表用 `库`.`表` 限定；任何一步失败都只是「没有样例」。
func (h *Handler) sampleForSQL(ctx context.Context, conn *model.MySQLConn, entries []model.MySQLAICatalogEntry, schema string) string {
	if len(entries) == 0 {
		return ""
	}
	targets := make([]sampleTarget, 0, len(entries))
	for _, e := range entries {
		targets = append(targets, sampleTarget{Schema: e.SchemaName, Table: e.TableName})
	}
	sess, err := h.openForSchema(conn, schema)
	if err != nil {
		return ""
	}
	defer sess.Close()

	sctx, cancel := context.WithTimeout(ctx, aiSampleTimeout)
	defer cancel()
	return samplePrompt(collectSamples(sctx, sess.db, targets))
}
