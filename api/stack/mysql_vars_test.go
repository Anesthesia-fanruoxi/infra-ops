package stack

import (
	"strings"
	"testing"

	"infra-ops/api/deploy"
	"infra-ops/api/shared"
	"infra-ops/store"
)

// TestNacosNodeScriptMySQLPort 锁住「地址带端口 → 脚本拼成 ip:3306:3306」这条事故。
//
// 约定：db_host 里的端口只由 api/shared.ApplyMySQLConn 拆一次，脚本直接读 {{db_port}}。
// 这里走的是真实渲染链路（与 stack_phase 一致），因此脚本里再出现手工切地址的代码，
// 或者模板漏声明 db_port，都会在这里露出来。
func TestNacosNodeScriptMySQLPort(t *testing.T) {
	d := store.FindBuiltinStack("nacos")
	if d == nil {
		t.Fatal("未找到 nacos 驱动")
	}
	script, err := store.LoadStackPhase(d, "cluster", "node")
	if err != nil {
		t.Fatal(err)
	}

	// 用户按习惯把端口写进地址（也是老任务参数的形态）
	params := map[string]string{
		"image":                 "nacos/nacos-server:v2.3.2",
		"cluster_name":          "nacos-cluster",
		"nacos_token":           "tok",
		"db_host":               "192.168.6.80:3306",
		"db_username":           "nacos",
		"db_password":           "P@ss-w0rd_test!",
		"db_admin_user":         "root",
		"db_admin_password":     "AdminP@ss!",
		"console_password":      "ConsoleP@ss!",
		"console_password_hash": "$2a$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUV",
		"home_dir":              "/data/nacos",
		"port":                  "8848",
	}
	expanded, err := shared.ApplyMySQLConn(params, nil, nil)
	if err != nil {
		t.Fatalf("展开 MySQL 目标失败: %v", err)
	}
	out, err := deploy.RenderScript(script, stackVarsJSON(d.Blueprint(), "cluster"), expanded)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}

	if strings.Contains(out, `MYSQL_HOST="192.168.6.80:3306"`) || strings.Contains(out, `DB_HOST="192.168.6.80:3306"`) {
		t.Fatal("地址里的端口没被拆掉：脚本拿到的仍是 host:port，拼到连接串就成了 ip:3306:3306")
	}
	if !strings.Contains(out, `DB_HOST="192.168.6.80"`) {
		t.Fatal("缺少裸主机的 DB_HOST 赋值")
	}
	if !strings.Contains(out, `DB_PORT="3306"`) {
		t.Fatal("db_port 没有被写进脚本：模板是否漏声明了 db_port")
	}
	if strings.Contains(out, "{{db_port}}") {
		t.Fatal("db_port 占位符没被替换：说明蓝图里没有声明该变量")
	}
	// 各脚本自治的程度要收敛：地址拆分只允许发生在 Go 侧
	if strings.Contains(out, "${DB_HOST##*:}") || strings.Contains(out, "${MYSQL_HOST%%*:}") {
		t.Fatal("脚本仍在自行切分 host[:port]，应改用平台下发的 db_host / db_port")
	}
}
