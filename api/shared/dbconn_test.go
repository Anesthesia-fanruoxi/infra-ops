package shared

import "testing"

// TestSplitMySQLHostPort 冻结「地址 + 端口」的唯一拆分口径。
//
// 手填 host:port 是使用者习惯、也是老任务参数的写法，兼容只允许存在于这一个函数里：
// 脚本拿到的一律是裸主机 + 数字端口，不需要再自己切分。
func TestSplitMySQLHostPort(t *testing.T) {
	cases := []struct {
		name, host, port   string
		wantHost, wantPort string
	}{
		{"仅主机", "192.168.6.80", "", "192.168.6.80", "3306"},
		{"主机+端口", "192.168.6.80:3306", "", "192.168.6.80", "3306"},
		{"非默认端口", "192.168.6.80:3307", "", "192.168.6.80", "3307"},
		{"地址里的端口优先于显式端口", "192.168.6.80:3307", "3308", "192.168.6.80", "3307"},
		{"只有显式端口", "192.168.6.80", "3309", "192.168.6.80", "3309"},
		{"尾冒号无端口", "192.168.6.80:", "", "192.168.6.80", "3306"},
		{"非法端口退回默认", "192.168.6.80", "abc", "192.168.6.80", "3306"},
		{"越界端口退回默认", "192.168.6.80:70000", "", "192.168.6.80", "3306"},
		{"首尾空格", " 192.168.6.80:3306 ", "", "192.168.6.80", "3306"},
	}
	for _, c := range cases {
		gotHost, gotPort := SplitMySQLHostPort(c.host, c.port)
		if gotHost != c.wantHost || gotPort != c.wantPort {
			t.Errorf("%s: SplitMySQLHostPort(%q,%q) = (%q,%q)，期望 (%q,%q)",
				c.name, c.host, c.port, gotHost, gotPort, c.wantHost, c.wantPort)
		}
	}
}

// TestApplyMySQLConnManualTarget 手填路径：db_host 带端口时被拆开写回，
// 脚本侧因此不会再拼出 ip:3306:3306。
func TestApplyMySQLConnManualTarget(t *testing.T) {
	params := map[string]string{VarDBHost: "192.168.6.80:3306", VarDBAdminUser: "root"}
	out, err := ApplyMySQLConn(params, nil, nil)
	if err != nil {
		t.Fatalf("手填地址不该报错: %v", err)
	}
	if out[VarDBHost] != "192.168.6.80" || out[VarDBPort] != "3306" {
		t.Fatalf("拆分结果错误: db_host=%q db_port=%q", out[VarDBHost], out[VarDBPort])
	}
	// 返回副本：落库参数保持原样，重放时仍按用户当时填的写法
	if params[VarDBHost] != "192.168.6.80:3306" {
		t.Fatalf("入参被就地改写: %q", params[VarDBHost])
	}
	if _, ok := params[VarDBPort]; ok {
		t.Fatal("不该往调用方的 map 里塞 db_port")
	}
}

// TestApplyMySQLConnNoTarget 没给连接也没填地址：不在这里报错（由脚本/必填校验兜住），
// 但 db_port 仍要有确定值，避免模板里漏出一个空端口。
func TestApplyMySQLConnNoTarget(t *testing.T) {
	out, err := ApplyMySQLConn(map[string]string{}, nil, nil)
	if err != nil {
		t.Fatalf("空参数不该报错: %v", err)
	}
	if out[VarDBPort] != "3306" {
		t.Fatalf("默认端口错误: %q", out[VarDBPort])
	}
	if HasMySQLTarget(out) {
		t.Fatal("没有连接也没有地址，不该被判定为有数据库目标")
	}
}
