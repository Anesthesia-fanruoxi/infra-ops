package k8s

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestChannelValidationMaskingAndSecrets(t *testing.T) {
	ch := notifyChannel{
		ID: "c1", Name: "值班群", Type: "dingtalk", Enabled: true, MinSeverity: "warning",
		Webhook: "https://oapi.dingtalk.com/robot/send?access_token=TOPSECRET", Secret: "SIGNSECRET",
		SMTPPass: "SMTPPASS", To: []string{"ops@example.com"}, SMTPHost: "smtp.example.com", From: "a@example.com",
	}
	view := ch.view()
	rawView, _ := json.Marshal(view)
	for _, forbidden := range []string{"TOPSECRET", "SIGNSECRET", "SMTPPASS", "access_token", `"webhook"`, `"secret"`, `"smtpPass"`} {
		if strings.Contains(string(rawView), forbidden) {
			t.Fatalf("channelView 泄漏敏感信息 %q: %s", forbidden, rawView)
		}
	}
	if !view.HasWebhook || !view.HasSecret || !view.HasSMTPPass || view.WebhookMasked != "https://oapi.dingtalk.com/••••（已隐藏）" {
		t.Fatalf("渠道脱敏视图异常：%+v", view)
	}
	if maskWebhook("") != "" || maskWebhook("not a url") != "已配置（隐藏）" {
		t.Fatal("maskWebhook 边界处理异常")
	}

	validCases := []notifyChannel{
		{ID: "c1", Name: "钉钉", Type: "dingtalk", MinSeverity: "warning", Webhook: "https://oapi.dingtalk.com/robot/send?access_token=x"},
		{ID: "c2", Name: "企微", Type: "wecom", MinSeverity: "info", Webhook: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=x"},
		{ID: "c3", Name: "飞书", Type: "feishu", MinSeverity: "critical", Webhook: "https://open.feishu.cn/open-apis/bot/v2/hook/x"},
		{ID: "c4", Name: "Webhook", Type: "webhook", MinSeverity: "warning", Webhook: "http://hooks.internal/alert"},
		{ID: "c5", Name: "邮件", Type: "email", MinSeverity: "warning", SMTPHost: "smtp.example.com", From: "alert@example.com", To: []string{"ops@example.com"}},
	}
	for i := range validCases {
		if err := validateChannel(&validCases[i]); err != nil {
			t.Fatalf("合法渠道 %s 校验失败：%v", validCases[i].Name, err)
		}
	}
	if validCases[4].SMTPPort != 587 || validCases[0].RepeatMinutes != 60 || validCases[0].TimeStart != "00:00" || validCases[0].TimeEnd != "23:59" {
		t.Fatal("渠道默认值未填充")
	}
	invalidCases := map[string]notifyChannel{
		"空名称":      {ID: "c1", Type: "dingtalk", Webhook: "https://a.example/x"},
		"类型非法":     {ID: "c1", Name: "x", Type: "sms", Webhook: "https://a.example/x"},
		"级别非法":     {ID: "c1", Name: "x", Type: "dingtalk", MinSeverity: "fatal", Webhook: "https://a.example/x"},
		"时间格式":     {ID: "c1", Name: "x", Type: "dingtalk", TimeStart: "25:00", Webhook: "https://a.example/x"},
		"重复间隔":     {ID: "c1", Name: "x", Type: "dingtalk", RepeatMinutes: -1, Webhook: "https://a.example/x"},
		"重试次数":     {ID: "c1", Name: "x", Type: "dingtalk", Retries: 6, Webhook: "https://a.example/x"},
		"模板过长":     {ID: "c1", Name: "x", Type: "dingtalk", Template: strings.Repeat("a", 2001), Webhook: "https://a.example/x"},
		"规则非法":     {ID: "c1", Name: "x", Type: "dingtalk", RuleIDs: []string{"bad id"}, Webhook: "https://a.example/x"},
		"钉钉非HTTPS": {ID: "c1", Name: "x", Type: "dingtalk", Webhook: "http://a.example/x"},
		"地址为空":     {ID: "c1", Name: "x", Type: "dingtalk"},
		"地址非法":     {ID: "c1", Name: "x", Type: "webhook", Webhook: "ftp://a.example/x"},
		"SMTP主机空":  {ID: "c1", Name: "x", Type: "email", From: "a@example.com", To: []string{"b@example.com"}},
		"发件人非法":    {ID: "c1", Name: "x", Type: "email", SMTPHost: "smtp.example.com", From: "bad", To: []string{"b@example.com"}},
		"收件人为空":    {ID: "c1", Name: "x", Type: "email", SMTPHost: "smtp.example.com", From: "a@example.com", To: []string{}},
		"收件人非法":    {ID: "c1", Name: "x", Type: "email", SMTPHost: "smtp.example.com", From: "a@example.com", To: []string{"bad@"}},
	}
	for name, c := range invalidCases {
		cc := c
		if err := validateChannel(&cc); err == nil {
			t.Fatalf("%s 应校验失败：%+v", name, c)
		}
	}

	existing := &notifyChannel{ID: "c1", Webhook: "https://oapi.example/old?token=OLD", Secret: "OLD-SECRET", SMTPPass: "OLD-PASS"}
	merged := mergeChannelSecrets(notifyChannel{Webhook: "", Secret: "", SMTPPass: "", Name: "新名称"}, existing)
	if merged.Webhook != existing.Webhook || merged.Secret != "OLD-SECRET" || merged.SMTPPass != "OLD-PASS" || merged.ID != "c1" {
		t.Fatalf("空白字段应保留原密钥：%+v", merged)
	}
	merged = mergeChannelSecrets(notifyChannel{Name: "x", Webhook: "https://new.example/••••（已隐藏）", Secret: "NEW"}, existing)
	if !strings.HasPrefix(merged.Webhook, "https://oapi.example/old") || merged.Secret != "NEW" || merged.SMTPPass != "OLD-PASS" {
		t.Fatalf("脱敏占位不应覆盖原 Webhook：%+v", merged)
	}
	merged = mergeChannelSecrets(notifyChannel{Name: "x", Webhook: "https://new.example/hook", Secret: "NEW", SMTPPass: "NEWPASS"}, existing)
	if merged.Webhook != "https://new.example/hook" || merged.Secret != "NEW" || merged.SMTPPass != "NEWPASS" {
		t.Fatalf("显式新值应覆盖：%+v", merged)
	}

	errText := sanitizeNotifyError(errors.New("Post \"https://oapi.dingtalk.com/robot/send?access_token=SECRET\": dial tcp timeout\nline2" + strings.Repeat("x", 400)))
	if strings.Contains(errText, "https://") || strings.Contains(errText, "SECRET") || strings.Contains(errText, "\n") || len([]rune(errText)) > 322 {
		t.Fatalf("错误脱敏失败：%q", errText)
	}
	if !strings.Contains(errText, "webhook 地址已隐藏") {
		t.Fatalf("错误脱敏未替换地址：%q", errText)
	}
}

func TestLegacyFeishuWebhook(t *testing.T) {
	ch := notifyChannel{ID: "fs", Name: "飞书", Type: "feishu", Enabled: true, Webhook: "https://OPEN.feishu.cn/open-apis/bot/hook/hidden"}
	if !ch.view().LegacyFeishu || strings.Contains(ch.view().WebhookMasked, "hidden") || !errors.Is(validateChannel(&ch), errLegacyFeishu) {
		t.Fatal("旧版机器人应提示更换地址且不显示明文")
	}
	ch.Enabled = false
	if err := validateChannel(&ch); err != nil {
		t.Fatal("旧版机器人仍应允许停用", err)
	}
	for _, hook := range []string{"https://open.feishu.cn/open-apis/bot/v2/hook/example", "https://relay.example/open-apis/bot/hook/example"} {
		ch.Webhook, ch.Enabled = hook, true
		if ch.view().LegacyFeishu || validateChannel(&ch) != nil {
			t.Fatal("不能误判 v2 或代理地址")
		}
	}
}

func runNotifyAdapterTest(t *testing.T, scenario string) {
	t.Helper()
	python, err := exec.LookPath("python")
	if err != nil {
		python, err = exec.LookPath("python3")
	}
	if err != nil {
		t.Skip("适配器集成测试需要 Python 3")
	}
	cmd := exec.Command(python, "-I", "-X", "utf8", "-c", "import sys; exec(sys.stdin.buffer.read().decode('utf8'), {'__name__':'adapter_test'})")
	cmd.Dir = t.TempDir()
	cmd.Stdin = strings.NewReader(notifyAdapterScript + `
DATA_DIR = "."
STATE_FILE, HISTORY_FILE, NOTIFY_FILE = "state.json", "history.jsonl", "notify.jsonl"
channel = dict(id="fs", enabled=True, type="feishu", webhook="https://example.invalid/hook", timeStart="00:00", timeEnd="00:00")
load_channels = lambda: [channel]
` + scenario)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("通知适配器验证失败 %v: %s", err, out)
	}
}

func TestFeishuSingleAlertRequest(t *testing.T) {
	runNotifyAdapterTest(t, `
import io
requests = []
def capture(req, **kwargs):
    requests.append(req)
    response = io.BytesIO(b'{"code":0}')
    response.status = 200
    return response
urllib.request.urlopen = capture

CLUSTER_NAME = "测试环境"
name = "容器频繁重启"
obj = "jxh-yjb-middleware/seata-server-67b478b4ff-bj2kc"
namespace, pod = obj.split("/")
alert = dict(fingerprint="restart", startsAt="2026-12-18T09:27:30Z", endsAt="2026-12-18T09:37:30Z",
             labels=dict(rule_id="restarts", rule_name=name, severity="warning", namespace=namespace, pod=pod),
             annotations=dict(summary=name+" · "+obj, value="11", threshold="> 5 次/小时", duration="5m",
                              description="近 1 小时容器重启次数过多，请排查应用或节点问题。"))
for status, prefix, state, color in [("firing","警告","触发中","orange"), ("resolved","已恢复","已恢复","green")]:
    if status == "resolved":
        channel["secret"] = "test-secret"
    process_alerts([dict(alert, status=status)])
    assert len(requests) == 1, "单对象告警应只发送一次"
    req = requests.pop()
    assert req.full_url == channel["webhook"] and req.get_method() == "POST", "飞书请求目标或方法错误"
    assert req.get_header("Content-type").startswith("application/json"), "飞书请求应使用 JSON"
    body = json.loads(req.data)
    assert body.get("msg_type") == "interactive" and not {"text","content","title"}.intersection(body), "飞书消息退回了纯文本"
    if channel.get("secret"):
        key = (body["timestamp"] + "\n" + channel["secret"]).encode()
        assert body["sign"] == base64.b64encode(hmac.digest(key, b"", "sha256")).decode(), "飞书卡片签名错误"
    card = body["card"]
    title = f"【{prefix}】{name}"
    assert card["header"]["template"] == color and card["header"]["title"]["content"] == title, "飞书卡片标题或颜色错误"
    assert json.dumps(card, ensure_ascii=False).count(name) == 1, "卡片正文重复了标题"
    fields = {f["text"]["content"] for el in card["elements"] for f in el.get("fields", [])}
    assert {"集群　测试环境", "状态　"+state, "告警阈值　> 5 次/小时", "持续时间　5m"} <= fields, "告警字段缺失"
    detail = "\n".join(el["text"]["content"] for el in card["elements"] if "text" in el)
    assert obj in detail and "当前值　11" in detail and "触发 2026-12-18 17:27:30 UTC+8" in detail, "对象、当前值或触发时间缺失"
    assert ("恢复 2026-12-18 17:37:30 UTC+8" in detail) == (status == "resolved"), "恢复时间显示异常"
    record = read_jsonl(NOTIFY_FILE, 1)[0]
    assert record["status"] == "success" and record["eventStatus"] == status and record.get("messageType") == "interactive", "发送记录与请求不符"
`)
}

func TestFeishuGroupedCards(t *testing.T) {
	if !strings.Contains(alertmanagerConfig, "group_by: ['rule_id', 'alertname', 'severity']") {
		t.Fatal("Alertmanager 未按规则分组")
	}
	for _, r := range monitorResources("standard", "test") {
		name := str(obj(r.body["metadata"])["name"])
		if str(r.body["kind"]) != "Deployment" {
			continue
		}
		ann := obj(obj(obj(obj(r.body["spec"])["template"])["metadata"])["annotations"])
		if name == "alertmanager" && ann["infra-ops.io/alertmanager-config"] != revision([]byte(alertmanagerConfig)) {
			t.Fatal("分组配置更新不会触发重启")
		}
		if name == "notify-adapter" && ann["infra-ops.io/notify-script"] != revision([]byte(notifyAdapterScript)) {
			t.Fatal("通知脚本更新不会触发重启")
		}
	}
	body, _ := json.Marshal(robotMessage(notifyChannel{Type: "feishu"}, feishuSample("测试集群")))
	for _, want := range []string{"interactive", "测试集群", "模拟触发", "orders/api-7b9d-2ktw/api", "payment/worker-6c8f-5jsm/worker", "2 个对象", "collapsible_panel", `"expanded":false`, "首次触发", "UTC+8", "worker　·　1 条"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("测试卡片缺少 %s: %s", want, body)
		}
	}
	runNotifyAdapterTest(t, `
sent = []
def http_post_json(url, body):
    assert url == channel["webhook"]
    sent.append(body)
    return 200, '{"code":0}'

def pod(i, rule="restart", status="firing", severity="warning"):
    return dict(status=status, fingerprint=str(i), startsAt="2026-12-22T02:43:30Z", endsAt="2026-12-22T02:48:30Z",
                labels=dict(rule_id=rule, rule_name=rule, severity=severity, namespace="ns"+str(i), pod="api", container="app"),
                annotations=dict(value=i, threshold="> 5", duration="5m", summary=rule+" · api", description="check logs"))

sample=[pod(i) for i in range(6)]
for i,a in enumerate(sample):
    a["labels"]["container"]="seata-server" if i<2 else "ysh-signature"
sample[3]["startsAt"]="2026-12-21T21:38:30Z"
sample[4]["startsAt"]="2026-12-22T06:40:00+08:00"
parts=feishu_elements(sample,True)
panels=[el for el in parts if el["tag"]=="collapsible_panel"]
assert all(el["expanded"] is False for el in panels)
assert [el["header"]["title"]["content"] for el in panels]==["ysh-signature　·　4 条","seata-server　·　2 条"]
assert [len(el["elements"]) for el in panels]==[4,2]
assert [c["elements"][0]["content"] for c in parts[0]["columns"]]==["影响范围\n**6 个 Pod**","命名空间\n**6**","首次触发 · UTC+8\n**2026-12-22 05:38:30**"]
assert "恢复 2026-12-22 10:48:30 UTC+8" in str(panels) and "06:40:00 UTC+8" in str(panels)
assert card_time("2026-12-22T17:02:03Z")=="2026-12-23 01:02:03 UTC+8"
process_alerts([pod(1),pod(2),pod(2),pod(3,"oom"),pod(4,status="resolved"),pod(5,severity="critical")])
assert len(sent)==4 and all(b["msg_type"]=="interactive" for b in sent), sent
assert [b["card"]["header"]["template"] for b in sent]==["orange","orange","green","red"]
s=json.dumps(sent[0],ensure_ascii=False)
assert s.count("restart")==1 and "ns1/api/app" in s and "ns2/api/app" in s and "ns3" not in s and "恢复" not in s
assert "恢复" in json.dumps(sent[2],ensure_ascii=False)
assert len(read_jsonl(HISTORY_FILE,0))==5
records=read_jsonl(NOTIFY_FILE,0)
assert len(records)==4 and [m["value"] for m in records[0]["members"]]==["1","2"]
process_alerts([pod(1),pod(2),pod(6)])
assert len(sent)==5 and "ns6/api" in str(sent[-1]) and "ns1/api" not in str(sent[-1])
process_alerts([pod(1,status="resolved"),pod(2,status="resolved")])
assert len(sent)==6 and "ns1/api" in str(sent[-1]) and "ns2/api" in str(sent[-1])
process_alerts([pod(i) for i in range(10,21)])
assert len(sent)==8 and "ns20/api" in str(sent[-1])
oversize=[pod(i) for i in range(30,40)]
for a in oversize:
    a["annotations"]["description"]="告警详情"*125+a["fingerprint"]
before=len(sent)
process_alerts(oversize)
assert len(sent)>before+1 and all(len(json.dumps(b,ensure_ascii=False).encode())<=16000 for b in sent[before:])
del sent[before:]
channel["template"]="{{title}}\r\n{{object}}"
process_alerts([pod(21),pod(22)])
assert len(sent)==10 and sent[-1]["msg_type"]=="interactive" and str(sent[-1]).count("restart")==1
channel["template"]=""
channel["type"]="webhook"
process_alerts([pod(23),pod(24)])
assert len(sent)==12 and len(sent[-1]["alerts"])==1
channel["type"]="feishu"
channel["ruleIds"]=["restart"]
channel["sendResolved"]=False
excluded=pod(41)
excluded["labels"]["channel_ids"]="other"
process_alerts([excluded,pod(42,"oom"),pod(43,status="resolved")])
assert len(sent)==12
def http_post_json(url,body):
    return 200, '{"code":1001,"msg":"failed"}'
process_alerts([pod(44),pod(45)])
assert read_jsonl(NOTIFY_FILE,1)[0]["status"]=="failed"
assert not any(k.startswith("send:fs|44|") or k.startswith("send:fs|45|") for k in load_state())
for reply in ['{}', '{"code":0,"StatusCode":19001}']:
    def http_post_json(url, body):
        return 200, reply
    process_alerts([pod(44)])
    assert read_jsonl(NOTIFY_FILE,1)[0]["status"]=="failed"
channel["webhook"]="https://open.feishu.cn/open-apis/bot/hook/hidden"
process_alerts([pod(44)])
assert "/bot/v2/hook/" in read_jsonl(NOTIFY_FILE,1)[0]["error"]
`)
}

func TestNotificationProtocols(t *testing.T) {
	now := time.UnixMilli(1700000000123)
	signed := dingTalkSignedURL("https://oapi.dingtalk.com/robot/send?access_token=x", "secret", now)
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("timestamp") != "1700000000123" || u.Query().Get("access_token") != "x" {
		t.Fatalf("钉钉签名 URL 参数异常：%s", signed)
	}
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write([]byte("1700000000123\nsecret"))
	if u.Query().Get("sign") != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		t.Fatal("钉钉签名计算结果不一致")
	}
	if dingTalkSignedURL("https://e/x", "", now) != "https://e/x" {
		t.Fatal("无密钥不应追加签名参数")
	}
	ts, sign := feishuSign("fssecret", time.Unix(1700000000, 0))
	if ts != "1700000000" {
		t.Fatal("飞书时间戳错误", ts)
	}
	fmac := hmac.New(sha256.New, []byte(ts+"\nfssecret"))
	if sign != base64.StdEncoding.EncodeToString(fmac.Sum(nil)) {
		t.Fatal("飞书签名计算错误")
	}
	if ts2, sign2 := feishuSign("", time.Unix(1700000000, 0)); ts2 != "1700000000" || sign2 != "" {
		t.Fatal("无密钥飞书签名异常")
	}

	type recorded struct {
		method, contentType, query string
		body                       string
	}
	var mu sync.Mutex
	var calls []recorded
	retryCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, recorded{r.Method, r.Header.Get("Content-Type"), r.URL.RawQuery, string(b)})
		mu.Unlock()
		switch r.URL.Path {
		case "/ding":
			q := r.URL.Query()
			var payload struct {
				MsgType  string            `json:"msgtype"`
				Markdown map[string]string `json:"markdown"`
			}
			if json.Unmarshal(b, &payload) != nil || payload.MsgType != "markdown" || payload.Markdown["title"] == "" || q.Get("timestamp") == "" || q.Get("sign") == "" {
				t.Errorf("钉钉请求异常：%s", b)
			}
			fmt.Fprint(w, `{"errcode":0,"errmsg":"ok"}`)
		case "/ding-fail":
			fmt.Fprint(w, `{"errcode":310000,"errmsg":"sign not match"}`)
		case "/wecom":
			var payload struct {
				MsgType  string            `json:"msgtype"`
				Markdown map[string]string `json:"markdown"`
			}
			if json.Unmarshal(b, &payload) != nil || payload.MsgType != "markdown" || !strings.Contains(payload.Markdown["content"], "Test") {
				t.Errorf("企微请求异常：%s", b)
			}
			fmt.Fprint(w, `{"errcode":0}`)
		case "/wecom-fail":
			fmt.Fprint(w, `{"errcode":93000,"errmsg":"invalid webhook url"}`)
		case "/feishu":
			var payload struct {
				Timestamp string `json:"timestamp"`
				Sign      string `json:"sign"`
				MsgType   string `json:"msg_type"`
				Card      struct {
					Header struct {
						Title    struct{ Content string }
						Template string
					}
					Elements []object
				}
			}
			if json.Unmarshal(b, &payload) != nil || payload.MsgType != "interactive" || payload.Timestamp == "" || payload.Sign == "" || payload.Card.Header.Title.Content != "标题" || payload.Card.Header.Template != "red" || len(payload.Card.Elements) == 0 {
				t.Errorf("飞书请求异常：%s", b)
			}
			m := hmac.New(sha256.New, []byte(payload.Timestamp+"\nFSSECRET"))
			if payload.Sign != base64.StdEncoding.EncodeToString(m.Sum(nil)) {
				t.Error("飞书请求签名校验失败")
			}
			fmt.Fprint(w, `{"code":0}`)
		case "/feishu-fail":
			fmt.Fprint(w, `{"code":19021,"msg":"sign match fail"}`)
		case "/feishu-invalid":
			fmt.Fprint(w, `{}`)
		case "/webhook":
			var payload map[string]any
			if json.Unmarshal(b, &payload) != nil || payload["title"] == "" || payload["content"] == "" || payload["cluster"] != "集群A" || payload["timestamp"] == "" {
				t.Errorf("Webhook 请求异常：%s", b)
			}
			if alerts, ok := payload["alerts"].([]any); !ok || len(alerts) != 1 {
				t.Errorf("Webhook alerts 缺失：%s", b)
			}
			fmt.Fprint(w, `{"ok":true}`)
		case "/retry":
			mu.Lock()
			retryCount++
			n := retryCount
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(500)
				return
			}
			fmt.Fprint(w, `{"ok":true}`)
		case "/fail":
			w.WriteHeader(502)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ctx := context.Background()
	payload := notifyPayload{
		Title: "标题", Content: "Test 内容", Severity: "critical", Status: "firing", Cluster: "集群A",
		Alerts: []notifyAlert{{Status: "firing", Labels: map[string]string{"severity": "critical"}}},
	}
	if err := sendChannel(ctx, notifyChannel{Type: "dingtalk", Webhook: server.URL + "/ding", Secret: "DS"}, payload); err != nil {
		t.Fatal("钉钉发送失败", err)
	}
	if err := sendChannel(ctx, notifyChannel{Type: "dingtalk", Webhook: server.URL + "/ding-fail"}, payload); err == nil || !strings.Contains(err.Error(), "钉钉机器人返回错误") || !strings.Contains(err.Error(), "310000") {
		t.Fatalf("钉钉错误处理异常：%v", err)
	}
	if err := sendChannel(ctx, notifyChannel{Type: "wecom", Webhook: server.URL + "/wecom"}, payload); err != nil {
		t.Fatal("企微发送失败", err)
	}
	if err := sendChannel(ctx, notifyChannel{Type: "wecom", Webhook: server.URL + "/wecom-fail"}, payload); err == nil || !strings.Contains(err.Error(), "企业微信机器人返回错误") {
		t.Fatalf("企微错误处理异常：%v", err)
	}
	if err := sendChannel(ctx, notifyChannel{Type: "feishu", Webhook: server.URL + "/feishu", Secret: "FSSECRET"}, payload); err != nil {
		t.Fatal("飞书发送失败", err)
	}
	if err := sendChannel(ctx, notifyChannel{Type: "feishu", Webhook: server.URL + "/feishu-fail"}, payload); err == nil || !strings.Contains(err.Error(), "飞书机器人返回错误") || !strings.Contains(err.Error(), "19021") {
		t.Fatalf("飞书错误处理异常：%v", err)
	}
	if err := sendChannel(ctx, notifyChannel{Type: "feishu", Webhook: server.URL + "/feishu-invalid"}, payload); err == nil {
		t.Fatal("无有效回执不能报告卡片发送成功")
	}
	if err := sendChannel(ctx, notifyChannel{Type: "webhook", Webhook: server.URL + "/webhook"}, payload); err != nil {
		t.Fatal("Webhook 发送失败", err)
	}
	if err := sendChannelWithRetry(ctx, notifyChannel{Type: "webhook", Webhook: server.URL + "/retry", Retries: 1}, payload); err != nil || retryCount != 2 {
		t.Fatalf("失败重试逻辑异常：err=%v calls=%d", err, retryCount)
	}
	if err := sendChannel(ctx, notifyChannel{Type: "webhook", Webhook: server.URL + "/fail"}, payload); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("HTTP 失败应报错：%v", err)
	}
	if err := sendChannel(ctx, notifyChannel{Type: "email"}, payload); err == nil || !strings.Contains(err.Error(), "缺少收件人") {
		t.Fatalf("邮件缺收件人应报错：%v", err)
	}
	if err := testNotifyChannel(ctx, notifyChannel{Type: "webhook", Webhook: server.URL + "/webhook"}, "集群A"); err != nil {
		t.Fatal("测试通知失败", err)
	}
	// 最近一次测试通知 body 应包含测试标识与集群名
	mu.Lock()
	last := calls[len(calls)-1]
	mu.Unlock()
	if !strings.Contains(last.body, "测试通知") || !strings.Contains(last.body, "集群A") {
		t.Fatalf("测试通知内容异常：%s", last.body)
	}
	// 适配器脚本需具备关键协议与渠道过滤实现
	for _, want := range []string{"channel_ids", "/config/secret/channels.json", `kind == "dingtalk"`, `kind == "wecom"`, `kind == "feishu"`, `kind == "email"`, `kind == "webhook"`, "hmac.new", "create_default_context"} {
		if !strings.Contains(notifyAdapterScript, want) {
			t.Fatalf("通知适配器脚本缺少 %s", want)
		}
	}
}

func TestChannelsSecretRoundtrip(t *testing.T) {
	var mu sync.Mutex
	var stored object
	postCount, patchCount := 0, 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == channelsSecretPath && r.Method == "GET":
			if stored == nil {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(stored)
		case r.URL.Path == "/api/v1/namespaces/"+monitorNS+"/secrets" && r.Method == "POST":
			var body object
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				w.WriteHeader(400)
				return
			}
			postCount++
			meta := obj(body["metadata"])
			meta["uid"] = "secret-1"
			meta["resourceVersion"] = "6"
			stored = body
			// 返回体模拟 Secret 对象（不含敏感回显）
			_ = json.NewEncoder(w).Encode(object{"metadata": object{"name": channelsSecret, "resourceVersion": "6"}})
		case r.URL.Path == channelsSecretPath && r.Method == "PATCH":
			var body object
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				w.WriteHeader(400)
				return
			}
			if obj(body["metadata"])["resourceVersion"] != "6" {
				w.WriteHeader(409)
				return
			}
			patchCount++
			obj(stored["data"])["channels.json"] = obj(body["data"])["channels.json"]
			stored["metadata"] = object{"name": channelsSecret, "namespace": monitorNS, "resourceVersion": "7"}
			_ = json.NewEncoder(w).Encode(object{"metadata": object{"resourceVersion": "7"}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	v := connection{Server: server.URL, Token: "t", CA: ca}
	ctx := context.Background()

	channels, configured, err := v.listChannels(ctx)
	if err != nil || configured || len(channels) != 0 {
		t.Fatal("缺 Secret 时应返回空渠道", err, configured, channels)
	}
	ch := notifyChannel{ID: "c1", Name: "值班群", Type: "webhook", Enabled: true, MinSeverity: "warning", Webhook: "https://hooks.example/secret-token", Secret: "s", Retries: 1, RepeatMinutes: 30, SendResolved: true, TimeStart: "00:00", TimeEnd: "23:59"}
	if err := validateChannel(&ch); err != nil {
		t.Fatal(err)
	}
	// 首次保存必须 POST 集合路径（而不是 PATCH 集合）
	if err := v.saveChannels(ctx, []notifyChannel{ch}); err != nil {
		t.Fatal(err)
	}
	if postCount != 1 || patchCount != 0 || stored == nil {
		t.Fatalf("创建 Secret 应使用 POST：post=%d patch=%d", postCount, patchCount)
	}
	encoded := str(obj(stored["data"])["channels.json"])
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || !strings.Contains(string(decoded), "secret-token") {
		t.Fatalf("Secret 数据编码异常：%v %s", err, decoded)
	}
	got, configured, err := v.listChannels(ctx)
	if err != nil || !configured || len(got) != 1 || got[0].Webhook != ch.Webhook || got[0].Secret != "s" {
		t.Fatalf("渠道回读失败：%v %+v", err, got)
	}
	updated := ch
	updated.Name = "更新渠道"
	updated.Enabled = false
	if err := v.saveChannels(ctx, []notifyChannel{updated}); err != nil {
		t.Fatal(err)
	}
	if patchCount != 1 || postCount != 1 {
		t.Fatalf("更新已有 Secret 应使用 PATCH：post=%d patch=%d", postCount, patchCount)
	}
	got, _, err = v.listChannels(ctx)
	if err != nil || len(got) != 1 || got[0].Name != "更新渠道" || got[0].Enabled {
		t.Fatalf("更新后回读失败：%v %+v", err, got)
	}
}
