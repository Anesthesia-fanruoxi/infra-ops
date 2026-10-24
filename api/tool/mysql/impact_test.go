package mysql

import "testing"

// TestParseStmtPlanAction 动作解析：建表 / 加字段 / 加索引 / 删列 / 清表 / 带 WHERE 的 DML。
func TestParseStmtPlanAction(t *testing.T) {
	cases := []struct {
		sql        string
		wantAction string
		wantSchema string
		wantTable  string
	}{
		{"CREATE TABLE `t` (id int)", actCreateTable, "", "t"},
		{"CREATE TABLE IF NOT EXISTS db1.t (id int)", actCreateTable, "db1", "t"},
		{"CREATE TABLE t AS SELECT * FROM src", actCreateTable, "", "t"},
		{"CREATE UNIQUE INDEX idx_a ON db1.t (a)", actCreateIndex, "db1", "t"},
		{"ALTER TABLE `db1`.`t` ADD COLUMN c int", actAddColumn, "db1", "t"},
		{"ALTER TABLE t ADD c int", actAddColumn, "", "t"},
		{"ALTER TABLE t ADD INDEX idx_c (c)", actAddIndex, "", "t"},
		{"ALTER TABLE t ADD UNIQUE KEY uk_c (c)", actAddIndex, "", "t"},
		{"ALTER TABLE t MODIFY COLUMN c varchar(20)", actModifyColumn, "", "t"},
		{"ALTER TABLE t CHANGE COLUMN a b int", actChangeColumn, "", "t"},
		{"ALTER TABLE t DROP COLUMN c", actDropColumn, "", "t"},
		{"ALTER TABLE t DROP INDEX idx_c", actDropIndex, "", "t"},
		{"ALTER TABLE t ENGINE=InnoDB", actRebuild, "", "t"},
		{"ALTER TABLE t CONVERT TO CHARACTER SET utf8mb4", actRebuild, "", "t"},
		{"DROP TABLE IF EXISTS db1.t", actDropTable, "db1", "t"},
		{"DROP INDEX idx_c ON t", actDropIndex, "", "t"},
		{"TRUNCATE TABLE t", actTruncate, "", "t"},
		{"TRUNCATE t", actTruncate, "", "t"},
		{"OPTIMIZE TABLE t", actRebuild, "", "t"},
		{"UPDATE t SET a=1", actUpdate, "", "t"},
		{"UPDATE LOW_PRIORITY db1.t SET a=1 WHERE id=1", actUpdate, "db1", "t"},
		{"DELETE FROM t WHERE id=1", actDelete, "", "t"},
		{"INSERT INTO t (a) VALUES (1)", actInsert, "", "t"},
	}
	for _, tc := range cases {
		kind, typ := classifySQL(tc.sql)
		p := parseStmtPlan(tc.sql, statementInfo{Kind: kind, Type: typ})
		if p.action != tc.wantAction {
			t.Fatalf("%q 动作 = %q，期望 %q", tc.sql, p.action, tc.wantAction)
		}
		if p.table != tc.wantTable || p.schema != tc.wantSchema {
			t.Fatalf("%q 目标 = %q.%q，期望 %q.%q", tc.sql, p.schema, p.table, tc.wantSchema, tc.wantTable)
		}
	}
}

// TestParseStmtPlanWhere 有 WHERE 的判定不能被字符串字面量里的 WHERE 骗过。
func TestParseStmtPlanWhere(t *testing.T) {
	cases := []struct {
		sql  string
		want bool
	}{
		{"UPDATE t SET a=1 WHERE id=1", true},
		{"UPDATE t SET a=1", false},
		{"UPDATE t SET note='WHERE 1=1'", false}, // 值里的关键字不算条件
		{"DELETE FROM t WHERE created_at < '2020-01-01'", true},
		{"DELETE FROM t LIMIT 100", false},
	}
	for _, tc := range cases {
		kind, typ := classifySQL(tc.sql)
		p := parseStmtPlan(tc.sql, statementInfo{Kind: kind, Type: typ})
		if p.hasWhere != tc.want {
			t.Fatalf("%q hasWhere = %v，期望 %v", tc.sql, p.hasWhere, tc.want)
		}
	}
}

// TestAlterClauses 子句切分：括号内的逗号不能当分隔符，否则一个 ADD INDEX 会被拆成两条。
func TestAlterClauses(t *testing.T) {
	sql := "ALTER TABLE t ADD INDEX idx_ab (a, b), ADD COLUMN c varchar(10) NOT NULL DEFAULT 'x,y'"
	got := alterClauses(sql)
	if len(got) != 2 {
		t.Fatalf("切出 %d 个子句，期望 2：%q", len(got), got)
	}
	if classifyAlterClause(got[0]) != actAddIndex {
		t.Fatalf("第一个子句判为 %q，期望 %q", classifyAlterClause(got[0]), actAddIndex)
	}
	if classifyAlterClause(got[1]) != actAddColumn {
		t.Fatalf("第二个子句判为 %q，期望 %q", classifyAlterClause(got[1]), actAddColumn)
	}
}

// TestAlterSubCount 子操作计数：按真实子句数，ALGORITHM= / LOCK= 这类修饰不算动作。
func TestAlterSubCount(t *testing.T) {
	sql := "ALTER TABLE t ADD COLUMN a int, ADD COLUMN b int"
	kind, typ := classifySQL(sql)
	p := parseStmtPlan(sql, statementInfo{Kind: kind, Type: typ})
	if p.subCount != 2 {
		t.Fatalf("subCount = %d，期望 2", p.subCount)
	}
	if p.action != actAddColumn || len(p.subOps) != 1 || p.subOps[0] != "新增字段" {
		t.Fatalf("动作/种类 = %q / %v，期望 add_column / [新增字段]", p.action, p.subOps)
	}

	withAlgo := "ALTER TABLE t ADD COLUMN a int, ALGORITHM=INPLACE"
	kind, typ = classifySQL(withAlgo)
	p = parseStmtPlan(withAlgo, statementInfo{Kind: kind, Type: typ})
	if p.subCount != 1 {
		t.Fatalf("ALGORITHM 子句不应计入动作数，subCount = %d", p.subCount)
	}
}

// TestGradeByRows 同一动作按数据量分三档，且阈值就是 50 万 / 100 万。
func TestGradeByRows(t *testing.T) {
	ver8 := parseVersion("8.0.36")
	ver57 := parseVersion("5.7.44-log")
	cases := []struct {
		name string
		plan stmtPlan
		st   tableStat
		ver  serverVersion
		want string
	}{
		{"建空表永远低风险", stmtPlan{action: actCreateTable}, tableStat{}, ver8, impactInfo},
		{"小表加字段(8.0)走 INSTANT", stmtPlan{action: actAddColumn, table: "t"}, tableStat{known: true, exists: true, rows: 10, exact: true}, ver8, impactInfo},
		{"大表加字段(8.0)仍提示数据量", stmtPlan{action: actAddColumn, table: "t"}, tableStat{known: true, exists: true, rows: 3_000_000}, ver8, impactNotice},
		{"49 万行改字段", stmtPlan{action: actModifyColumn, table: "t"}, tableStat{known: true, exists: true, rows: 490_000, exact: true}, ver57, impactNotice},
		{"50 万行改字段", stmtPlan{action: actModifyColumn, table: "t"}, tableStat{known: true, exists: true, rows: 500_000, exact: true}, ver57, impactWarning},
		{"99 万行改字段", stmtPlan{action: actModifyColumn, table: "t"}, tableStat{known: true, exists: true, rows: 990_000, exact: true}, ver57, impactWarning},
		{"100 万行加字段(5.7)锁表", stmtPlan{action: actAddColumn, table: "t"}, tableStat{known: true, exists: true, rows: 1_000_000, exact: true}, ver57, impactDanger},
		{"显式 COPY 放弃 INSTANT", stmtPlan{action: actAddColumn, table: "t", copyAlgo: true}, tableStat{known: true, exists: true, rows: 2_000_000}, ver8, impactDanger},
		{"未取到表信息只提示", stmtPlan{action: actModifyColumn, table: "t"}, tableStat{}, ver57, impactNotice},
		{"表不存在要报错", stmtPlan{action: actModifyColumn, table: "t"}, tableStat{known: true, exists: false}, ver57, impactWarning},
	}
	for _, tc := range cases {
		got := gradePlan(tc.plan, tc.st, tc.ver)
		if got.Severity != tc.want {
			t.Fatalf("%s：severity = %q，期望 %q（%s）", tc.name, got.Severity, tc.want, got.Summary)
		}
	}
}

// TestGradeDML WHERE 条件决定 DML 的分级。
func TestGradeDML(t *testing.T) {
	st := tableStat{known: true, exists: true, rows: 2_000_000}

	noWhere := gradePlan(stmtPlan{action: actUpdate, table: "t"}, st, serverVersion{})
	if noWhere.Severity != impactDanger {
		t.Fatalf("无 WHERE 的 UPDATE 应为 danger，实际 %q", noWhere.Severity)
	}
	withWhere := gradePlan(stmtPlan{action: actDelete, table: "t", hasWhere: true}, st, serverVersion{})
	if withWhere.Severity != impactWarning {
		t.Fatalf("有 WHERE 的 DELETE 应为 warning，实际 %q", withWhere.Severity)
	}
	withLimit := gradePlan(stmtPlan{action: actDelete, table: "t", hasWhere: true, hasLimit: true}, st, serverVersion{})
	if withLimit.Severity != impactNotice {
		t.Fatalf("带 LIMIT 的 DELETE 应为 notice，实际 %q", withLimit.Severity)
	}
}

// TestVersionInstant 版本到在线 DDL 能力的映射（8.0.12 加列 / 8.0.29 删列）。
func TestVersionInstant(t *testing.T) {
	cases := []struct {
		ver        string
		addInstant bool
		dropInstant bool
	}{
		{"5.7.44-log", false, false},
		{"8.0.11", false, false},
		{"8.0.12", true, false},
		{"8.0.29", true, true},
		{"8.4.0", true, true},
		{"10.3.39-MariaDB", true, false},
	}
	for _, tc := range cases {
		v := parseVersion(tc.ver)
		if v.instantAddColumn() != tc.addInstant {
			t.Fatalf("%s instantAddColumn = %v，期望 %v", tc.ver, v.instantAddColumn(), tc.addInstant)
		}
		if v.instantDropColumn() != tc.dropInstant {
			t.Fatalf("%s instantDropColumn = %v，期望 %v", tc.ver, v.instantDropColumn(), tc.dropInstant)
		}
	}
}

// TestBuildImpactHeadline 多语句取最高级，并把最严重那条的结论作为 headline。
func TestBuildImpactHeadline(t *testing.T) {
	sqlText := "CREATE TABLE a (id int); DROP TABLE b"
	stmts, an := analyzeSQL(sqlText)
	plans := make([]stmtPlan, 0, len(stmts))
	for i, raw := range stmts {
		plans = append(plans, parseStmtPlan(raw, an.Statements[i]))
	}
	im := buildImpact(plans, map[string]tableStat{}, serverVersion{})
	if im.Severity != impactDanger {
		t.Fatalf("整体 severity = %q，期望 danger", im.Severity)
	}
	if im.Headline == "" {
		t.Fatal("headline 不能为空")
	}
	if len(im.Statements) != 2 {
		t.Fatalf("语句数 = %d，期望 2", len(im.Statements))
	}
	if im.Statements[0].ActionText != "新建表" {
		t.Fatalf("第一条动作 = %q，期望 新建表", im.Statements[0].ActionText)
	}
}
