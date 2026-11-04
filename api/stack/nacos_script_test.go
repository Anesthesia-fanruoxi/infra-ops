package stack

import (
	"strings"
	"testing"

	"infra-ops/api/deploy"
	"infra-ops/store"
)

// TestNacosNodeScriptBootstrap 验证 Nacos 节点脚本「不用先手工建库建用户」这条改造。
//
// 这四个断言各自对应一次真实事故：
//   - @@NACOS_SQL@@ 没内联 → 容器里执行的是字面量，表建不出来；
//   - 哈希占位符没替换 → users 表存的是 "{{console_password_hash}}"，控制台登不上；
//   - 建库/建用户语句缺失 → 又回到「先去 MySQL 上建账号」的老路；
//   - 残留旧的 NACOS_USER_PLACEHOLDER → 说明脚本还在用 sed 替换那条老路径。
func TestNacosNodeScriptBootstrap(t *testing.T) {
	d := store.FindBuiltinStack("nacos")
	if d == nil {
		t.Fatal("未找到 nacos 驱动")
	}
	script, err := store.LoadStackPhase(d, "cluster", "node")
	if err != nil {
		t.Fatal(err)
	}

	const hash = "$2a$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUV"
	params := map[string]string{
		"image":                 "nacos/nacos-server:v2.3.2",
		"cluster_name":          "nacos-cluster",
		"nacos_token":           "tok",
		"db_host":               "10.0.0.9",
		"db_port":               "3306",
		"db_username":           "nacos",
		"db_password":           "P@ss-w0rd_test!",
		"db_admin_user":         "root",
		"db_admin_password":     "AdminP@ss!",
		"console_password":      "ConsoleP@ss!",
		"console_password_hash": hash,
		"home_dir":              "/data/nacos",
		"port":                  "8848",
	}
	out, err := deploy.RenderScript(script, stackVarsJSON(d.Blueprint(), "cluster"), params)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}

	if strings.Contains(out, "@@NACOS_SQL@@") {
		t.Fatal("建表 SQL 没有被内联进脚本")
	}
	if strings.Contains(out, "{{console_password_hash}}") {
		t.Fatal("控制台密码哈希没替换：users 表会存进占位符，登录必然失败")
	}
	if !strings.Contains(out, hash) {
		t.Fatal("哈希没有注入到脚本里")
	}
	if strings.Contains(out, "NACOS_USER_PLACEHOLDER") {
		t.Fatal("仍在用 sed 替换占位符的老路径")
	}
	// 建库语句用的是 shell 变量（运行时展开），这里同时断言变量定义存在
	if !strings.Contains(out, `DB_NAME="nacos"`) {
		t.Fatal("缺少库名定义")
	}
	if !strings.Contains(out, "CREATE DATABASE IF NOT EXISTS ${DB_NAME}") {
		t.Fatal("缺少建库语句：用户还得自己去 MySQL 上建库")
	}
	if !strings.Contains(out, "GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, ALTER, INDEX, REFERENCES ON ${DB_NAME}.*") {
		t.Fatal("缺少库级最小权限授权语句")
	}
	if !strings.Contains(out, `IDENTIFIED BY '${DB_PASS}'`) {
		t.Fatal("建用户语句里没有注入业务账号密码")
	}
	// 表已存在（旧模板建的 / 重装）时，控制台密码必须被同步成本次参数值，
	// 否则脚本打印的新密码根本登不进去
	if !strings.Contains(out, "UPDATE users SET password='${CONSOLE_HASH}'") {
		t.Fatal("缺少控制台密码同步语句")
	}
	// 权限必须限定在库内，绝不能出现全局 *.* 授权
	if strings.Contains(out, "ON *.*") {
		t.Fatal("出现了全局授权：应用账号不该拥有实例级权限")
	}
	// 集群部署不允许平台自建 MySQL：compose 里不能再出现 mysql 服务（镜像/root 密码/容器名）
	for _, banned := range []string{"MYSQL_ROOT_PASSWORD", "container_name: nacos-mysql", "mysql_image"} {
		if strings.Contains(out, banned) {
			t.Fatalf("脚本仍含自建 MySQL 的痕迹（%s）：数据库必须是已有实例", banned)
		}
	}
	if !strings.Contains(out, "必须指定 MySQL 地址") {
		t.Fatal("缺少「必须指定 MySQL 地址」的硬校验：留空会退化成自动创建")
	}
}
