package hostsec

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"infra-ops/model"
	"infra-ops/store"
	"infra-ops/store/repo"
)

// fixture 用真实的采集输出形态构造（格式与 collect.go 的 echo/grep 一致）。
var autostartFixture = sections{
	"UNITS": `UNIT FILE                  STATE     PRESET
auditd.service             enabled   enabled
crond.service              enabled   enabled
sshd.service               enabled   enabled
8 unit files listed.`,
	"AUTOSTART": `--- running services ---
  auditd.service    loaded active running Security Auditing Service
--- non-package enabled units ---
unit: uploadcd.service (/etc/systemd/system/uploadcd.service)
[Unit]
Description=Upload Console
[Service]
ExecStart=-/opt/uploadcd/bin/start -c /etc/uploadcd.yml
User=root
Restart=always
WorkingDirectory=/opt/uploadcd
--- drop-in /etc/systemd/system/uploadcd.service.d ---
[Service]
LimitNOFILE=65535
--- user units ---
drwx------. 3 root root 4096 Nov 10 10:00 /root/.config/systemd/user
-rw-r--r--. 1 root root  200 Nov 10 10:00 evil.service
--- supervisor ---
--- /etc/supervisord.d/app.conf
[program:app]
command=/usr/local/bin/app -c /etc/app.conf
user=root
--- all drop-ins ---
/etc/systemd/system/sshd.service.d/limits.conf
--- sysv init.d ---
NetworkManager
crond	0:off	1:off	2:on	3:on	4:on	5:on	6:off
--- modules-load / modprobe ---
--- /etc/modules-load.d/foo.conf
foo
install xfs /tmp/x`,
	"CRON": `*/5 * * * * /usr/local/bin/beacon --silent
0 2 * * * /home/deploy/bin/sync.sh
file: /etc/crontab
SHELL=/bin/bash
17 * * * * root cd / && run-parts --report /etc/cron.hourly
file: /etc/cron.d/app
0 3 * * * root /opt/app/backup.sh`,
	"ATJOB": `3	Tue Nov 11 10:00:00 2025 a root
--- at -c（前 3 个任务正文尾部）---
--- job 3
#!/bin/sh
cd /root
/tmp/.x/run.sh &`,
	"RC": `file: /etc/rc.local
/opt/foo/start.sh
file: /etc/ld.so.preload
/lib64/libhide.so`,
	"CONTAINER": `/nginx privileged=false restart=always net=bridge mounts=2
/tool privileged=true restart=no net=host mounts=1`,
	"TIMERS": `NEXT                        LEFT  LAST                        PASSED  UNIT                ACTIVATES
Tue 2025-11-11 10:00:00 CST  1h    Mon 2025-11-10 10:00:00 CST 23h ago logrotate.timer     logrotate.service`,
}

// findItem 按来源与名称取一条，找不到直接 Fatal。
func findItem(t *testing.T, items []AutostartItem, source, name string) AutostartItem {
	t.Helper()
	for _, it := range items {
		if it.Source == source && it.Name == name {
			return it
		}
	}
	t.Fatalf("未找到自启项 %s/%s（共 %d 条）", source, name, len(items))
	return AutostartItem{}
}

// TestParseAutostartSources 七类来源都要能认出来，且关键字段（ExecStart/User）不丢。
func TestParseAutostartSources(t *testing.T) {
	items := ParseAutostart(autostartFixture)

	// systemd：包管理 unit 只有名字（来自 UNITS）
	if it := findItem(t, items, "systemd", "sshd.service"); it.Target != "" {
		t.Fatalf("sshd.service 不该有 ExecStart（UNITS 段没有 unit 原文）：%+v", it)
	}
	// systemd：非包管理 unit 合并后要带 ExecStart/User，且去掉 systemd 的 - 前缀
	up := findItem(t, items, "systemd", "uploadcd.service")
	if up.Target != "/opt/uploadcd/bin/start -c /etc/uploadcd.yml" {
		t.Fatalf("ExecStart 解析错误：%q", up.Target)
	}
	if up.User != "root" || !strings.Contains(up.Note, "非包管理") {
		t.Fatalf("unit 元信息不全：%+v", up)
	}
	// 同一条 unit 不能因为 UNITS 与 AUTOSTART 都出现而重复
	n := 0
	for _, it := range items {
		if it.Name == "uploadcd.service" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("uploadcd.service 出现 %d 次，应合并为 1 条", n)
	}

	// drop-in 要能反推出作用的 unit；风险列不标（真实环境里代理/资源限制类 drop-in 很常见）
	dp := findItem(t, items, "drop-in", "/etc/systemd/system/sshd.service.d/limits.conf")
	if dp.Target != "sshd.service" || dp.Risk != "" {
		t.Fatalf("drop-in 解析错误：%+v", dp)
	}
	// 用户级 unit
	findItem(t, items, "systemd-user", "evil.service")
	// supervisor program
	sup := findItem(t, items, "supervisor", "app")
	if sup.Target != "/usr/local/bin/app -c /etc/app.conf" || sup.User != "root" {
		t.Fatalf("supervisor 解析错误：%+v", sup)
	}
	// SysV：只认 chkconfig :on，目录里躺着但未启用的脚本不算自启项
	findItem(t, items, "sysv", "crond")
	for _, it := range items {
		if it.Source == "sysv" && it.Name == "NetworkManager" {
			t.Fatalf("未启用的 init.d 脚本不该进自启清单：%+v", it)
		}
	}
	// 内核模块加载面：modules-load.d 与 modprobe install 指令
	findItem(t, items, "module", "foo")
	mod := findItem(t, items, "module", "modprobe install")
	if mod.Risk != "danger" {
		t.Fatalf("modprobe install 应标 danger：%+v", mod)
	}
}

// TestParseAutostartSchedule 定时任务：用户 crontab / 系统 crontab 的段位不同（系统多一个用户字段）。
func TestParseAutostartSchedule(t *testing.T) {
	items := ParseAutostart(autostartFixture)

	var root, sys, cronD *AutostartItem
	for i := range items {
		it := &items[i]
		if it.Source != "cron" {
			continue
		}
		switch it.Target {
		case "/usr/local/bin/beacon --silent":
			root = it
		case "cd / && run-parts --report /etc/cron.hourly":
			sys = it
		case "/opt/app/backup.sh":
			cronD = it
		}
	}
	if root == nil || root.Name != "*/5 * * * *" || root.User != "" {
		t.Fatalf("用户 crontab 解析错误：%+v", root)
	}
	if sys == nil || sys.User != "root" || sys.Name != "17 * * * *" {
		t.Fatalf("/etc/crontab 解析错误（应有用户字段）：%+v", sys)
	}
	if cronD == nil || cronD.User != "root" || cronD.Name != "0 3 * * *" {
		t.Fatalf("/etc/cron.d 解析错误：%+v", cronD)
	}
	// SHELL=/bin/bash 这类环境变量行不能当成任务
	for _, it := range items {
		if it.Source == "cron" && strings.Contains(it.Target, "SHELL=") {
			t.Fatalf("环境变量行被当成定时任务：%+v", it)
		}
	}
}

// TestParseAutostartMisc 容器/at/rc.init/preload/timer 的取舍。
func TestParseAutostartMisc(t *testing.T) {
	items := ParseAutostart(autostartFixture)

	// restart=always 的容器会随 docker 起来，restart=no 的不会
	findItem(t, items, "container", "nginx")
	for _, it := range items {
		if it.Source == "container" && it.Name == "tool" {
			t.Fatalf("restart=no 的容器不该进自启清单：%+v", it)
		}
	}
	// at 任务取正文最后一条命令
	at := findItem(t, items, "at", "at 任务 #3")
	if at.Target != "/tmp/.x/run.sh &" {
		t.Fatalf("at 任务正文解析错误：%q", at.Target)
	}
	// rc.local 与 ld.so.preload
	if rc := findItem(t, items, "rc", "rc.local"); rc.Target != "/opt/foo/start.sh" {
		t.Fatalf("rc.local 解析错误：%+v", rc)
	}
	if pl := findItem(t, items, "preload", "/lib64/libhide.so"); pl.Risk != "danger" {
		t.Fatalf("ld.so.preload 应标 danger：%+v", pl)
	}
	// timer 要带上它激活的 service
	tm := findItem(t, items, "timer", "logrotate.timer")
	if tm.Target != "logrotate.service" {
		t.Fatalf("timer 解析错误：%+v", tm)
	}
}

// TestParseAutostartRiskOrder 排序：danger 在最前，方便一眼看到需要先处理的。
func TestParseAutostartRiskOrder(t *testing.T) {
	items := ParseAutostart(autostartFixture)
	if len(items) == 0 {
		t.Fatal("清单为空")
	}
	if items[0].Risk != "danger" {
		t.Fatalf("首条应为 danger，实际 %q（%s/%s）", items[0].Risk, items[0].Source, items[0].Name)
	}
	seen := map[string]bool{}
	for _, it := range items {
		seen[it.Risk] = true
	}
	if !seen["danger"] || !seen["warn"] {
		t.Fatalf("启发式标记没有生效：%v", seen)
	}
}

// TestAutostartRiskFindings 高危自启项必须作为 danger 发现项出现在「发现项」列表里，
// 而不是只藏在抽屉页签里——只看发现项的人会整体漏掉「重启后还在」这条线索。
func TestAutostartRiskFindings(t *testing.T) {
	if fs := autostartRiskFindings(sections{}); len(fs) != 0 {
		t.Fatalf("空段落不应产生发现项：%+v", fs)
	}
	fs := autostartRiskFindings(autostartFixture)
	if len(fs) != 1 || fs[0].Level != "danger" {
		t.Fatalf("应有 1 条 danger 发现项，实际 %+v", fs)
	}
	joined := strings.Join(fs[0].Evidence, "\n")
	if !strings.Contains(joined, "/tmp/") && !strings.Contains(joined, "ld.so.preload") {
		t.Fatalf("证据里应包含高危条目的执行目标：%s", joined)
	}
}

// TestAutostartEndpoint 接口层：按 host_id 读快照 → 解析 → 返回条目与计数。
// 不做缓存也不落新表，所以这里同时验证「快照没有时给空清单而不是报错」。
func TestAutostartEndpoint(t *testing.T) {
	if err := store.Open(filepath.Join(t.TempDir(), "hostsec-autostart.db")); err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	t.Cleanup(store.Close)

	rep := repo.NewHostsecReportRepo()
	raw := "===UNITS===\nsshd.service enabled\n===CRON===\n*/5 * * * * /tmp/x.sh\n"
	if err := rep.SaveSnapshot(&model.HostsecSnapshot{HostID: 7, HostName: "h7", Raw: raw}); err != nil {
		t.Fatalf("写入快照失败: %v", err)
	}

	h := NewHandler(Deps{Reports: rep})
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/hostsec/autostart", h.Autostart)

	call := func(q string) (int, struct {
		Code int `json:"code"`
		Data struct {
			Items  []AutostartItem `json:"items"`
			Danger int             `json:"danger"`
		} `json:"data"`
	}) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hostsec/autostart?"+q, nil))
		var body struct {
			Code int `json:"code"`
			Data struct {
				Items  []AutostartItem `json:"items"`
				Danger int             `json:"danger"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("响应不是 JSON：%s", w.Body.String())
		}
		return w.Code, body
	}

	status, body := call("host_id=7")
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("接口返回失败: http=%d code=%d", status, body.Code)
	}
	if len(body.Data.Items) != 2 {
		t.Fatalf("应有 2 条自启项（sshd + cron），实际 %+v", body.Data.Items)
	}
	if body.Data.Danger != 1 {
		t.Fatalf("danger 计数应为 1（/tmp 落点），实际 %d", body.Data.Danger)
	}

	// 没有快照的主机：空清单 + code 0，前端据此显示「还没采集」
	_, empty := call("host_id=999")
	if empty.Code != 0 || len(empty.Data.Items) != 0 {
		t.Fatalf("无快照应返回空清单，实际 %+v", empty)
	}
}

// TestParseAutostartEmpty 段缺失不能 panic，也不能造出条目。
func TestParseAutostartEmpty(t *testing.T) {
	if items := ParseAutostart(sections{}); len(items) != 0 {
		t.Fatalf("空段落应返回空清单，实际 %d 条", len(items))
	}
	if items := ParseAutostart(sections{"AUTOSTART": "supervisord: none"}); len(items) != 0 {
		t.Fatalf("无关键行时不应产出条目，实际 %+v", items)
	}
}
