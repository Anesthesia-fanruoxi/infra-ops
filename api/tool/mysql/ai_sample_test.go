package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	_ "modernc.org/sqlite" // 采样逻辑用内存库验证（语句是标准 SELECT * ... LIMIT，sqlite 也认反引号）
)

// newSampleDB 造一个内存库：一张表 + n 行数据（列名与值都刻意带中文、换行、超长文本）。
func newSampleDB(t *testing.T, tables, rows int) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	for i := 0; i < tables; i++ {
		name := fmt.Sprintf("t%d", i)
		if _, err := db.Exec("CREATE TABLE `" + name + "` (id INTEGER, name TEXT, memo TEXT)"); err != nil {
			t.Fatalf("建表失败: %v", err)
		}
		for r := 0; r < rows; r++ {
			if _, err := db.Exec("INSERT INTO `"+name+"` VALUES (?, ?, ?)",
				r+1, fmt.Sprintf("用户%d", r+1), "第一行\n第二行\t带制表符"); err != nil {
				t.Fatalf("插入失败: %v", err)
			}
		}
	}
	return db
}

// TestSampleTableCapsAtTenRows 用户口径：采样数据不得超过 10 条，传大了也要被压回 10。
func TestSampleTableCapsAtTenRows(t *testing.T) {
	db := newSampleDB(t, 1, 25)
	lines := sampleTable(context.Background(), db, "main", "t0", 99)
	if len(lines) != aiSampleRows {
		t.Fatalf("采样行数应为 %d，实际 %d", aiSampleRows, len(lines))
	}
	if !strings.HasPrefix(lines[0], "id=1, name=用户1, memo=") {
		t.Fatalf("行文本格式不对：%q", lines[0])
	}
}

// TestSampleCellSanitized 单元格：换行 / 制表压成空格，超长截断——一行样例必须还是一行。
func TestSampleCellSanitized(t *testing.T) {
	got := sanitizeCell("第一行\n第二行\t带制表符")
	if strings.ContainsAny(got, "\n\t") {
		t.Fatalf("样例单元格里还有换行或制表符：%q", got)
	}
	// truncateRunes 会多带一个省略号，故上限是 n+1
	long := sanitizeCell(strings.Repeat("字", aiSampleCellMax+20))
	if n := len([]rune(long)); n > aiSampleCellMax+1 {
		t.Fatalf("超长单元格没有截断：%d 个字", n)
	}
	if sanitizeCell("") != "''" {
		t.Fatal("空值应渲染成 ''")
	}
}

// TestCollectSamplesBudget 表数与总行数双上限：一次生成不能把整库搬进提示词。
func TestCollectSamplesBudget(t *testing.T) {
	db := newSampleDB(t, 10, 20)
	targets := make([]sampleTarget, 0, 10)
	for i := 0; i < 10; i++ {
		targets = append(targets, sampleTarget{Schema: "main", Table: fmt.Sprintf("t%d", i)})
	}
	groups := collectSamples(context.Background(), db, targets)

	if len(groups["main"]) > aiSampleTableMax {
		t.Fatalf("采样表数超过上限：%d > %d", len(groups["main"]), aiSampleTableMax)
	}
	total := 0
	for _, lines := range groups["main"] {
		total += len(lines)
		if len(lines) > aiSampleRows {
			t.Fatalf("单表采样超过 %d 行：%d", aiSampleRows, len(lines))
		}
	}
	if total > aiSampleRowMax {
		t.Fatalf("采样总行数超过上限：%d > %d", total, aiSampleRowMax)
	}
}

// TestSamplePromptShape 提示词段落：带库表限定、带「不要当过滤条件」的约束；没有数据时是空串。
func TestSamplePromptShape(t *testing.T) {
	if samplePrompt(nil) != "" {
		t.Fatal("没有采样数据时不应产生任何段落")
	}
	text := samplePrompt(map[string]map[string][]string{
		"cmdb": {"asset": {"id=1, name=交换机"}},
	})
	if !strings.Contains(text, "`cmdb`.`asset`") {
		t.Fatalf("段落里缺库表限定：%s", text)
	}
	if !strings.Contains(text, "id=1, name=交换机") {
		t.Fatalf("段落里缺样例行：%s", text)
	}
	if !strings.Contains(text, "不要把样例值直接当作过滤条件") {
		t.Fatalf("缺少「样例值不得当过滤条件」的约束：%s", text)
	}
	if !strings.Contains(text, fmt.Sprint(aiSampleRows)) {
		t.Fatalf("没写明每表最多多少行：%s", text)
	}
}
