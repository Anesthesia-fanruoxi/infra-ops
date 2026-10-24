package hostsec

import (
	"strings"
	"testing"
)

// TestMaskSecrets 口令/私钥掩码：值必须换掉、形态必须保留（AI 与人工都要能看出「这里有个口令」），
// 并且不能误伤证据正文——find 参数 / 独立 -p / /etc/passwd 路径 / ssh 配置项是实测最容易踩的假阳性。
func TestMaskSecrets(t *testing.T) {
	// 必须掩码：in → 结果必须包含 want（形态），且绝不能包含 leak（原值）
	must := []struct{ in, want, leak string }{
		{"es_pwd=3o487XAa1TH3hY4oiy6T92DS", "es_pwd=******", "3o487XAa1TH3hY4oiy6T92DS"},
		{"curl -u elastic:3o487XAa1TH3hY4oiy6T92DS -XGET", "-u elastic:******", "3o487XAa1TH3hY4oiy6T92DS"},
		{"mysql -uroot -pP@ssw0rd audit", "-p******", "P@ssw0rd"},
		{"redis-cli --password=hunter2 GET k", "--password=******", "hunter2"},
		{"token=ghp_abcdef123456", "token=******", "ghp_abcdef123456"},
		{"db passwd: S3cr3t!", "passwd=******", "S3cr3t!"},
		{"url=https://admin:Pass123@es.internal:9200", "://******@", "Pass123"},
		{"Authorization: Bearer eyJhbGciOiJIUzI1NiJ9", "Authorization: ******", "eyJhbGciOiJIUzI1NiJ9"},
		{"curl -H 'Authorization: Basic dXNlcjpwYXNz'", "Authorization: ******", "dXNlcjpwYXNz"},
		{"export MY_SECRET_KEY=abcdef", "SECRET_KEY=******", "abcdef"},
		{"AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE", "ACCESS_KEY_ID=******", "AKIAIOSFODNN7EXAMPLE"},
		{"Environment=PASSPHRASE=abc123xyz", "PASSPHRASE=******", "abc123xyz"},
		{"Environment=AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI", "SECRET_ACCESS_KEY=******", "wJalrXUtnFEMI"},
	}
	for _, c := range must {
		got := maskSecrets(c.in)
		if strings.Contains(got, c.leak) {
			t.Errorf("口令值泄露: %q -> %q", c.in, got)
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("形态没保留（应含 %q）: %q -> %q", c.want, c.in, got)
		}
	}

	// 不许误伤：整行原样
	safe := []string{
		"find /data -xdev -perm -4000 -type f",            // -perm 不是 -p 密码
		"find . -name '*.log' -print0 | xargs -0 du -sh",  // -print0
		"mkdir -p /data/script",                           // 独立 -p
		"cp -p /etc/hosts /tmp/hosts.bak",                 // 独立 -p
		"ssh -p 2222 root@10.0.0.1",                       // 独立 -p 带值
		"-rwxr-xr-x 1 root root 27832 /usr/bin/passwd",    // 路径里的 passwd
		"file: /etc/passwd",                               // 路径里的 passwd
		"permitrootlogin yes",                             // sshd 配置项
		"PasswordAuthentication no",                       // 无分隔符不成 KV
		"PASS_MAX_DAYS=99999",                             // login.defs
		"python3 /opt/tool.py --port 8080 --profile prod", // --port / --profile
		"0 2 * * * root /data/script/delete_es_user.sh",   // cron 行
		"ss -tunlp | grep 8081",                           // 无凭据
		"ecs-assist-user ALL=(ALL) NOPASSWD:ALL",          // sudoers 免密标记不是口令（KV 曾误伤成 NOPASSWD=******）
	}
	for _, in := range safe {
		if got := maskSecrets(in); got != in {
			t.Errorf("误伤证据正文: %q -> %q", in, got)
		}
	}

	// PEM 私钥块：整段掩码
	pem := "catkey\n-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzZWRlZA==\nAAAAB3NzaC1yc2E=\n-----END OPENSSH PRIVATE KEY-----\ntail"
	got := maskSecrets(pem)
	if strings.Contains(got, "b3BlbnNzZWRlZA") || strings.Contains(got, "AAAAB3NzaC1yc2E") {
		t.Errorf("私钥内容泄露: %q", got)
	}
	if !strings.Contains(got, "已掩码") || !strings.Contains(got, "tail") {
		t.Errorf("PEM 掩码应保留块形态与上下文: %q", got)
	}

	// 幂等：重复掩码结果不变
	once := maskSecrets("mysql -uroot -pP@ssw0rd && es_pwd=abc123")
	if twice := maskSecrets(once); twice != once {
		t.Errorf("掩码应幂等: %q -> %q", once, twice)
	}

	// 实测泄露脚本（用户主机 delete_es_user.sh 的同形内容）：口令在变量赋值与 -u 两种形态出现，
	// 必须全掩；地址行与用户名白名单不能动。
	script := strings.Join([]string{
		"#!/bin/sh",
		"es_pwd=3o487XAa1TH3hY4oiy6T92DS",
		"es_addr=10.8.226.185:32007",
		`save_user="liyu|fengxubin|lijiacheng"`,
		`curl -s -u elastic:$es_pwd "http://$es_addr/_security/user"`,
	}, "\n")
	gotScript := maskSecrets(script)
	if strings.Contains(gotScript, "3o487XAa1TH3hY4oiy6T92DS") {
		t.Errorf("实测脚本口令泄露: %q", gotScript)
	}
	if !strings.Contains(gotScript, "es_pwd=******") || !strings.Contains(gotScript, "-u elastic:******") {
		t.Errorf("实测脚本掩码形态不对: %q", gotScript)
	}
	if !strings.Contains(gotScript, "es_addr=10.8.226.185:32007") || !strings.Contains(gotScript, "liyu|fengxubin") {
		t.Errorf("非凭据内容不能被改动: %q", gotScript)
	}
}

// TestMaskKeepsSectionMarkers 掩码在 ParseSections 之前跑（collectOne 的收口点），
// 必须不破坏分段标记与解析——这是全链路不变式。
func TestMaskKeepsSectionMarkers(t *testing.T) {
	raw := strings.Join([]string{
		"===OS===",
		"rocky|Rocky Linux 9.5",
		"===CRONSCRIPTS===",
		"--- /data/script/delete_es_user.sh",
		"#!/bin/sh",
		"es_pwd=3o487XAa1TH3hY4oiy6T92DS",
		`curl -s -u elastic:$es_pwd http://10.8.226.185:32007/_security/user`,
		"===NET===",
		`tcp LISTEN 0 128 0.0.0.0:22 users:(("sshd",pid=1,user=root))`,
		"",
	}, "\n")
	sec := ParseSections(maskSecrets(raw))
	if sec.Get("OS") != "rocky|Rocky Linux 9.5" {
		t.Fatalf("掩码后 OS 段解析不对: %q", sec.Get("OS"))
	}
	cs := sec.Get("CRONSCRIPTS")
	if strings.Contains(cs, "3o487XAa1TH3hY4oiy6T92DS") {
		t.Fatalf("掩码后脚本文本仍含口令: %q", cs)
	}
	if !strings.Contains(cs, "es_pwd=******") || !strings.Contains(cs, "-u elastic:******") {
		t.Fatalf("掩码后 CRONSCRIPTS 段形态不对: %q", cs)
	}
	if !strings.Contains(sec.Get("NET"), "0.0.0.0:22") {
		t.Fatalf("掩码后 NET 段不对: %q", sec.Get("NET"))
	}
}
