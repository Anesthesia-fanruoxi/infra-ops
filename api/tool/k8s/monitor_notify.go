package k8s

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	channelsSecret     = "notify-channels"
	channelsSecretPath = "/api/v1/namespaces/" + monitorNS + "/secrets/" + channelsSecret
	notifyAdapterBase  = "/api/v1/namespaces/" + monitorNS + "/services/http:notify-adapter:8080/proxy"
	feishuCardVersion  = 4
)

type notifyChannel struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Enabled       bool     `json:"enabled"`
	MinSeverity   string   `json:"minSeverity"`
	RuleIDs       []string `json:"ruleIds"`
	TimeStart     string   `json:"timeStart"`
	TimeEnd       string   `json:"timeEnd"`
	RepeatMinutes int      `json:"repeatMinutes"`
	SendResolved  bool     `json:"sendResolved"`
	Template      string   `json:"template"`
	Retries       int      `json:"retries"`
	Webhook       string   `json:"webhook,omitempty"`
	Secret        string   `json:"secret,omitempty"`
	SMTPHost      string   `json:"smtpHost,omitempty"`
	SMTPPort      int      `json:"smtpPort,omitempty"`
	SMTPUser      string   `json:"smtpUser,omitempty"`
	SMTPPass      string   `json:"smtpPass,omitempty"`
	From          string   `json:"from,omitempty"`
	To            []string `json:"to,omitempty"`
	UseTLS        bool     `json:"useTLS"`
}

type channelView struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Enabled       bool     `json:"enabled"`
	MinSeverity   string   `json:"minSeverity"`
	RuleIDs       []string `json:"ruleIds"`
	TimeStart     string   `json:"timeStart"`
	TimeEnd       string   `json:"timeEnd"`
	RepeatMinutes int      `json:"repeatMinutes"`
	SendResolved  bool     `json:"sendResolved"`
	Template      string   `json:"template"`
	Retries       int      `json:"retries"`
	WebhookMasked string   `json:"webhookMasked"`
	LegacyFeishu  bool     `json:"legacyFeishu,omitempty"`
	HasWebhook    bool     `json:"hasWebhook"`
	HasSecret     bool     `json:"hasSecret"`
	SMTPHost      string   `json:"smtpHost"`
	SMTPPort      int      `json:"smtpPort"`
	SMTPUser      string   `json:"smtpUser"`
	HasSMTPPass   bool     `json:"hasSmtpPass"`
	From          string   `json:"from"`
	To            []string `json:"to"`
	UseTLS        bool     `json:"useTLS"`
}

type channelsDocument struct {
	Channels []notifyChannel `json:"channels"`
}

func newChannelID() string {
	buf := make([]byte, 5)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("c%d", time.Now().UnixNano())
	}
	return "c" + hex.EncodeToString(buf)
}

func maskWebhook(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "已配置（隐藏）"
	}
	return u.Scheme + "://" + u.Host + "/••••（已隐藏）"
}

// 飞书官方旧版机器人只接收 title/text。代理地址仍由代理决定协议。
func (ch notifyChannel) legacyFeishu() bool {
	if ch.Type != "feishu" {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(ch.Webhook))
	return err == nil && strings.EqualFold(u.Hostname(), "open.feishu.cn") &&
		strings.HasPrefix(u.Path, "/open-apis/bot/hook/")
}

var errLegacyFeishu = errors.New("飞书旧版 Webhook 仅支持纯文本，请改用包含 /bot/v2/hook/ 的机器人地址")

func (ch notifyChannel) view() channelView {
	to := ch.To
	if to == nil {
		to = []string{}
	}
	rules := ch.RuleIDs
	if rules == nil {
		rules = []string{}
	}
	return channelView{
		ID: ch.ID, Name: ch.Name, Type: ch.Type, Enabled: ch.Enabled, MinSeverity: ch.MinSeverity,
		RuleIDs: rules, TimeStart: ch.TimeStart, TimeEnd: ch.TimeEnd, RepeatMinutes: ch.RepeatMinutes,
		SendResolved: ch.SendResolved, Template: ch.Template, Retries: ch.Retries,
		WebhookMasked: maskWebhook(ch.Webhook), HasWebhook: strings.TrimSpace(ch.Webhook) != "", LegacyFeishu: ch.legacyFeishu(),
		HasSecret: strings.TrimSpace(ch.Secret) != "", SMTPHost: ch.SMTPHost, SMTPPort: ch.SMTPPort,
		SMTPUser: ch.SMTPUser, HasSMTPPass: ch.SMTPPass != "", From: ch.From, To: to, UseTLS: ch.UseTLS,
	}
}

func channelViews(channels []notifyChannel) []channelView {
	out := make([]channelView, 0, len(channels))
	for _, ch := range channels {
		out = append(out, ch.view())
	}
	return out
}

var emailPattern = regexp.MustCompile(`^[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}$`)
var clockPattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
var urlInErrorPattern = regexp.MustCompile(`https?://[^\s"']+`)

func sanitizeNotifyError(err error) string {
	if err == nil {
		return ""
	}
	text := urlInErrorPattern.ReplaceAllString(err.Error(), "[webhook 地址已隐藏]")
	text = strings.ReplaceAll(text, "\n", " ")
	if len(text) > 320 {
		text = text[:320] + "…"
	}
	return text
}

func validateChannel(ch *notifyChannel) error {
	ch.Name = strings.TrimSpace(ch.Name)
	if ch.Name == "" || len(ch.Name) > 80 {
		return errors.New("请填写通知渠道名称（不超过 80 个字符）")
	}
	if ch.ID == "" {
		ch.ID = newChannelID()
	}
	if !ruleIDPattern(ch.ID) {
		return errors.New("渠道标识无效")
	}
	switch ch.Type {
	case "dingtalk", "wecom", "feishu", "email", "webhook":
	default:
		return errors.New("通知渠道类型无效")
	}
	if ch.MinSeverity == "" {
		ch.MinSeverity = "warning"
	}
	switch ch.MinSeverity {
	case "info", "warning", "critical":
	default:
		return errors.New("告警等级过滤无效")
	}
	if ch.TimeStart == "" {
		ch.TimeStart = "00:00"
	}
	if ch.TimeEnd == "" {
		ch.TimeEnd = "23:59"
	}
	if !clockPattern.MatchString(ch.TimeStart) || !clockPattern.MatchString(ch.TimeEnd) {
		return errors.New("通知时间段格式应为 HH:MM")
	}
	if ch.RepeatMinutes == 0 {
		ch.RepeatMinutes = 60
	}
	if ch.RepeatMinutes < 1 || ch.RepeatMinutes > 7*24*60 {
		return errors.New("重复通知间隔必须在 1 分钟到 7 天之间")
	}
	if ch.Retries < 0 || ch.Retries > 5 {
		return errors.New("失败重试次数必须在 0 到 5 之间")
	}
	if len(ch.Template) > 2000 {
		return errors.New("消息模板不能超过 2000 个字符")
	}
	for _, id := range ch.RuleIDs {
		if !ruleIDPattern(id) {
			return errors.New("关联规则标识无效")
		}
	}
	if ch.Type == "email" {
		ch.SMTPHost = strings.TrimSpace(ch.SMTPHost)
		if ch.SMTPHost == "" || strings.ContainsAny(ch.SMTPHost, " \r\n\t") {
			return errors.New("请填写有效的 SMTP 服务器地址")
		}
		if ch.SMTPPort == 0 {
			ch.SMTPPort = 587
		}
		if ch.SMTPPort < 1 || ch.SMTPPort > 65535 {
			return errors.New("SMTP 端口无效")
		}
		ch.From = strings.TrimSpace(ch.From)
		if !emailPattern.MatchString(ch.From) {
			return errors.New("请填写有效的发件人邮箱")
		}
		if len(ch.To) == 0 {
			return errors.New("请填写至少一个收件人邮箱")
		}
		for i, addr := range ch.To {
			addr = strings.TrimSpace(addr)
			if !emailPattern.MatchString(addr) {
				return errors.New("收件人邮箱格式无效：" + addr)
			}
			ch.To[i] = addr
		}
		return nil
	}
	ch.Webhook = strings.TrimSpace(ch.Webhook)
	if ch.Webhook == "" {
		return errors.New("请填写 Webhook 地址")
	}
	if len(ch.Webhook) > 2048 {
		return errors.New("Webhook 地址过长")
	}
	u, err := url.Parse(ch.Webhook)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("Webhook 地址必须是有效的 HTTP(S) URL")
	}
	if ch.Type != "webhook" && u.Scheme != "https" {
		return errors.New("机器人 Webhook 地址必须使用 HTTPS")
	}
	if ch.Enabled && ch.legacyFeishu() {
		return errLegacyFeishu
	}
	return nil
}

func (v connection) listChannels(ctx context.Context) ([]notifyChannel, bool, error) {
	raw, err := v.request(ctx, channelsSecretPath, "")
	if errors.Is(err, apiStatus(404)) {
		return []notifyChannel{}, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("读取通知渠道失败：%w", err)
	}
	var secret struct {
		Data map[string]string
	}
	if json.Unmarshal(raw, &secret) != nil {
		return nil, true, errors.New("通知渠道配置响应无效")
	}
	encoded := secret.Data["channels.json"]
	if encoded == "" {
		return []notifyChannel{}, true, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, true, errors.New("通知渠道配置解码失败")
	}
	var doc channelsDocument
	if json.Unmarshal(decoded, &doc) != nil {
		return nil, true, errors.New("通知渠道配置已损坏，请检查 Secret notify-channels")
	}
	if doc.Channels == nil {
		doc.Channels = []notifyChannel{}
	}
	return doc.Channels, true, nil
}

func (v connection) saveChannels(ctx context.Context, channels []notifyChannel) error {
	if channels == nil {
		channels = []notifyChannel{}
	}
	rawJSON, _ := json.Marshal(channelsDocument{Channels: channels})
	encoded := base64.StdEncoding.EncodeToString(rawJSON)
	raw, err := v.request(ctx, channelsSecretPath, "")
	if err == nil {
		var existing object
		if json.Unmarshal(raw, &existing) != nil {
			return errors.New("读取通知渠道配置失败")
		}
		meta := obj(existing["metadata"])
		body := object{
			"metadata": object{"resourceVersion": meta["resourceVersion"]},
			"data":     object{"channels.json": encoded},
		}
		if _, err := v.request(ctx, channelsSecretPath, mustJSON(body)); err != nil {
			return fmt.Errorf("保存通知渠道失败：%w", err)
		}
		return nil
	}
	if !errors.Is(err, apiStatus(404)) {
		return fmt.Errorf("读取通知渠道失败：%w", err)
	}
	body := object{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata": object{
			"name": channelsSecret, "namespace": monitorNS,
			"labels": object{"app.kubernetes.io/managed-by": "infra-ops", "app.kubernetes.io/part-of": "infra-ops-monitor"},
		},
		"data": object{"channels.json": encoded},
	}
	if _, err := v.requestMethod(ctx, "POST", "/api/v1/namespaces/"+monitorNS+"/secrets", mustJSON(body)); err != nil {
		return fmt.Errorf("创建通知渠道配置失败：%w", err)
	}
	return nil
}

// mergeChannelSecrets 在编辑渠道时保留未重新填写的敏感字段，避免前端拿到明文。
func mergeChannelSecrets(in notifyChannel, existing *notifyChannel) notifyChannel {
	if existing == nil {
		return in
	}
	if strings.TrimSpace(in.Webhook) == "" || strings.Contains(in.Webhook, "••••") {
		in.Webhook = existing.Webhook
	}
	if strings.TrimSpace(in.Secret) == "" {
		in.Secret = existing.Secret
	}
	if strings.TrimSpace(in.SMTPPass) == "" {
		in.SMTPPass = existing.SMTPPass
	}
	if in.ID == "" {
		in.ID = existing.ID
	}
	return in
}

// ---------- 通知协议实现 ----------

type notifyPayload struct {
	Title    string
	Content  string
	Severity string
	Status   string
	Alerts   []notifyAlert
	Cluster  string
}

type notifyAlert struct {
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    string            `json:"startsAt,omitempty"`
	EndsAt      string            `json:"endsAt,omitempty"`
	Fingerprint string            `json:"fingerprint,omitempty"`
}

func dingTalkSignedURL(webhook, secret string, now time.Time) string {
	if secret == "" {
		return webhook
	}
	ts := strconv.FormatInt(now.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "\n" + secret))
	sign := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	sep := "?"
	if strings.Contains(webhook, "?") {
		sep = "&"
	}
	return webhook + sep + "timestamp=" + ts + "&sign=" + sign
}

func feishuSign(secret string, now time.Time) (string, string) {
	ts := strconv.FormatInt(now.Unix(), 10)
	if secret == "" {
		return ts, ""
	}
	mac := hmac.New(sha256.New, []byte(ts+"\n"+secret))
	sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return ts, sign
}

func postJSON(ctx context.Context, client *http.Client, target string, body any) ([]byte, int, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, 0, errors.New("通知内容序列化失败")
	}
	req, err := http.NewRequestWithContext(ctx, "POST", target, bytes.NewReader(data))
	if err != nil {
		return nil, 0, errors.New("通知请求地址无效")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, errors.New("发送通知请求失败：" + sanitizeNotifyError(err))
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return bodyBytes, resp.StatusCode, fmt.Errorf("通知接口返回 HTTP %d", resp.StatusCode)
	}
	return bodyBytes, resp.StatusCode, nil
}

func defaultNotifyText(p notifyPayload) (string, string) {
	title := p.Title
	if title == "" {
		title = "infra-ops 监控告警"
	}
	content := p.Content
	if content == "" {
		content = title + "\n" + p.Cluster
	}
	return title, content
}

// Shared by the desktop sample and the adapter embedded in the suite.
const feishuRows = `[["集群","状态"],["告警阈值","持续时间"]]`
const feishuPanel = `{"tag":"collapsible_panel","expanded":false,
  "header":{"title":{"tag":"plain_text"},"padding":"8px","vertical_align":"center",
            "icon":{"tag":"standard_icon","token":"down-small-ccm_outlined","size":"16px 16px"},"icon_position":"right"},
  "border":{"color":"grey","corner_radius":"6px"},"padding":"8px"}`

var feishuZone = time.FixedZone("UTC+8", 8*3600)

const feishuTimeLayout = "2006-01-02 15:04:05 UTC+8"

func feishuSample(cluster string) notifyPayload {
	now := time.Now()
	return notifyPayload{Title: "【测试 · 警告】容器频繁重启 · 2 个对象", Severity: "warning", Status: "test", Cluster: cluster,
		Alerts: []notifyAlert{
			{StartsAt: now.Add(-6 * time.Minute).Format(time.RFC3339), Labels: map[string]string{"namespace": "orders", "pod": "api-7b9d-2ktw", "container": "api"}, Annotations: map[string]string{"value": "11", "threshold": "> 5 次/小时", "duration": "5 分钟"}},
			{StartsAt: now.Add(-5 * time.Minute).Format(time.RFC3339), Labels: map[string]string{"namespace": "payment", "pod": "worker-6c8f-5jsm", "container": "worker"}, Annotations: map[string]string{"value": "8"}},
		}, Content: "测试通知 · 示例数据，不代表真实故障"}
}

func feishuElements(p notifyPayload, title, content string, custom bool) []object {
	content = strings.TrimPrefix(content, title+"\n")
	if custom || len(p.Alerts) == 0 {
		return []object{{"tag": "div", "text": object{"tag": "plain_text", "content": content}}}
	}
	var rows [][]string
	if err := json.Unmarshal([]byte(feishuRows), &rows); err != nil {
		panic(err)
	}
	a := p.Alerts[0].Annotations
	state := map[string]string{"test": "模拟触发", "resolved": "已恢复", "firing": "触发中"}[p.Status]
	values := map[string]string{"集群": p.Cluster, "状态": state, "告警阈值": a["threshold"], "持续时间": a["duration"]}
	elements := []object{}
	for _, row := range rows {
		fields := []object{}
		for _, key := range row {
			v := values[key]
			if v == "" {
				v = "—"
			}
			fields = append(fields, object{"is_short": true, "text": object{"tag": "plain_text", "content": key + "　" + v}})
		}
		elements = append(elements, object{"tag": "div", "fields": fields})
	}
	var order []string
	groups := map[string][]object{}
	pods, namespaces := map[string]bool{}, map[string]bool{}
	var first time.Time
	for _, alert := range p.Alerts {
		name := previewObjectName(alert.Labels)
		value := alert.Annotations["value"]
		if value == "" {
			value = "—"
		}
		line := name + "\n当前值　" + value
		if t, err := time.Parse(time.RFC3339, alert.StartsAt); err == nil {
			line += "　·　触发 " + t.In(feishuZone).Format(feishuTimeLayout)
			if first.IsZero() || t.Before(first) {
				first = t
			}
		}
		if t, err := time.Parse(time.RFC3339, alert.EndsAt); err == nil && p.Status == "resolved" {
			line += "　·　恢复 " + t.In(feishuZone).Format(feishuTimeLayout)
		}
		entry := object{"tag": "div", "text": object{"tag": "plain_text", "content": line}}
		if len(p.Alerts) == 1 {
			elements = append(elements, object{"tag": "hr"}, entry)
			continue
		}
		ns := alert.Labels["namespace"]
		if ns != "" {
			namespaces[ns] = true
		}
		if pod := alert.Labels["pod"]; pod != "" {
			pods[ns+"/"+pod] = true
		}
		group := "对象明细"
		for _, k := range []string{"service", "deployment", "statefulset", "daemonset", "container", "job"} {
			if alert.Labels[k] != "" {
				group = alert.Labels[k]
				break
			}
		}
		if groups[group] == nil {
			order = append(order, group)
		}
		groups[group] = append(groups[group], entry)
	}
	if len(order) > 0 {
		stats := fmt.Sprintf("%d 个对象", len(p.Alerts))
		if len(pods) > 0 {
			stats = fmt.Sprintf("%d 个 Pod", len(pods))
		}
		columns := []object{}
		addMetric := func(label, value string, weight int) {
			columns = append(columns, object{"tag": "column", "width": "weighted", "weight": weight, "elements": []object{{"tag": "markdown", "content": label + "\n**" + value + "**", "text_align": "center"}}})
		}
		addMetric("影响范围", stats, 1)
		if len(namespaces) > 0 {
			addMetric("命名空间", fmt.Sprint(len(namespaces)), 1)
		}
		if !first.IsZero() {
			addMetric("首次触发 · UTC+8", first.In(feishuZone).Format("2006-01-02 15:04:05"), 2)
		}
		elements = append([]object{{"tag": "column_set", "flex_mode": "none", "background_style": "grey", "columns": columns}}, elements...)
		for _, name := range order {
			var panel object
			if err := json.Unmarshal([]byte(feishuPanel), &panel); err != nil {
				panic(err)
			}
			obj(obj(panel["header"])["title"])["content"] = fmt.Sprintf("%s　·　%d 条", name, len(groups[name]))
			panel["elements"] = groups[name]
			elements = append(elements, panel)
		}
	}
	if content != "" {
		elements = append(elements, object{"tag": "hr"}, object{"tag": "note", "elements": []object{{"tag": "plain_text", "content": content}}})
	}
	return elements
}

func robotMessage(ch notifyChannel, p notifyPayload) object {
	title, content := defaultNotifyText(p)
	if ch.Type == "feishu" {
		color := map[string]string{"critical": "red", "warning": "orange"}[p.Severity]
		if color == "" {
			color = "blue"
		}
		if p.Status == "resolved" {
			color = "green"
		}
		return object{"msg_type": "interactive", "card": object{
			"header":   object{"template": color, "title": object{"tag": "plain_text", "content": title}},
			"elements": feishuElements(p, title, content, ch.Template != ""),
		}}
	}
	if ch.Template == "" {
		clean := strings.NewReplacer("<", "＜", ">", "＞", "[", "［", "]", "］", "*", "＊")
		head := "### " + clean.Replace(title)
		if ch.Type == "wecom" {
			color := "warning"
			if p.Status == "resolved" {
				color = "info"
			}
			head = `**<font color="` + color + `">` + clean.Replace(title) + "</font>**"
		}
		lines := []string{head}
		for _, line := range strings.Split(strings.TrimPrefix(content, title+"\n"), "\n") {
			key, value, ok := strings.Cut(clean.Replace(line), "：")
			if ok {
				line = "**" + key + "**　" + value
			} else {
				line = key
			}
			lines = append(lines, "> "+line)
		}
		content = strings.Join(lines, "\n\n")
	}
	if ch.Type == "wecom" {
		return object{"msgtype": "markdown", "markdown": object{"content": content}}
	}
	return object{"msgtype": "markdown", "markdown": object{"title": title, "text": content}}
}

func sendChannel(ctx context.Context, ch notifyChannel, payload notifyPayload) error {
	title, content := defaultNotifyText(payload)
	timeoutCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 12 * time.Second}
	switch ch.Type {
	case "dingtalk":
		target := dingTalkSignedURL(ch.Webhook, ch.Secret, time.Now())
		body := robotMessage(ch, payload)
		resp, _, err := postJSON(timeoutCtx, client, target, body)
		if err != nil {
			return err
		}
		var reply struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if json.Unmarshal(resp, &reply) == nil && reply.ErrCode != 0 {
			return fmt.Errorf("钉钉机器人返回错误（%d）：%s", reply.ErrCode, reply.ErrMsg)
		}
		return nil
	case "wecom":
		body := robotMessage(ch, payload)
		resp, _, err := postJSON(timeoutCtx, client, ch.Webhook, body)
		if err != nil {
			return err
		}
		var reply struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if json.Unmarshal(resp, &reply) == nil && reply.ErrCode != 0 {
			return fmt.Errorf("企业微信机器人返回错误（%d）：%s", reply.ErrCode, reply.ErrMsg)
		}
		return nil
	case "feishu":
		if ch.legacyFeishu() {
			return errLegacyFeishu
		}
		ts, sign := feishuSign(ch.Secret, time.Now())
		body := robotMessage(ch, payload)
		if sign != "" {
			body["timestamp"] = ts
			body["sign"] = sign
		}
		resp, _, err := postJSON(timeoutCtx, client, ch.Webhook, body)
		if err != nil {
			return err
		}
		var reply struct {
			Code          *int   `json:"code"`
			Msg           string `json:"msg"`
			StatusCode    *int   `json:"StatusCode"`
			StatusMessage string `json:"StatusMessage"`
		}
		if json.Unmarshal(resp, &reply) != nil || (reply.Code == nil && reply.StatusCode == nil) {
			return errors.New("未收到有效的飞书机器人响应，无法确认卡片发送结果")
		}
		if reply.Code != nil && *reply.Code != 0 {
			return fmt.Errorf("飞书机器人返回错误（%d）：%s", *reply.Code, reply.Msg)
		}
		if reply.StatusCode != nil && *reply.StatusCode != 0 {
			return fmt.Errorf("飞书机器人返回错误（%d）：%s", *reply.StatusCode, reply.StatusMessage)
		}
		return nil
	case "webhook":
		body := map[string]any{
			"title":     title,
			"content":   content,
			"text":      content,
			"severity":  payload.Severity,
			"status":    payload.Status,
			"cluster":   payload.Cluster,
			"alerts":    payload.Alerts,
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}
		_, _, err := postJSON(timeoutCtx, client, ch.Webhook, body)
		return err
	case "email":
		return sendEmail(ctx, ch, title, content)
	default:
		return errors.New("不支持的通知渠道类型")
	}
}

func sanitizeHeader(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

func sendEmail(ctx context.Context, ch notifyChannel, subject, body string) error {
	host := sanitizeHeader(ch.SMTPHost)
	port := ch.SMTPPort
	if port == 0 {
		port = 587
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	from := sanitizeHeader(ch.From)
	to := make([]string, 0, len(ch.To))
	for _, item := range ch.To {
		to = append(to, sanitizeHeader(item))
	}
	if len(to) == 0 {
		return errors.New("缺少收件人")
	}
	var msg strings.Builder
	msg.WriteString("From: " + from + "\r\n")
	msg.WriteString("To: " + strings.Join(to, ", ") + "\r\n")
	msg.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", sanitizeHeader(subject)) + "\r\n")
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	msg.WriteString("Content-Transfer-Encoding: 8bit\r\n\r\n")
	msg.WriteString(strings.ReplaceAll(body, "\n", "\r\n"))
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var conn net.Conn
	var err error
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if ch.UseTLS && port == 465 {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsConf)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return errors.New("连接 SMTP 服务器失败：" + sanitizeNotifyError(err))
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return errors.New("建立 SMTP 会话失败：" + sanitizeNotifyError(err))
	}
	defer client.Close()
	if ch.UseTLS && port != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsConf); err != nil {
				return errors.New("SMTP STARTTLS 握手失败：" + sanitizeNotifyError(err))
			}
		}
	}
	if ch.SMTPUser != "" {
		auth := smtp.PlainAuth("", ch.SMTPUser, ch.SMTPPass, host)
		if err := client.Auth(auth); err != nil {
			return errors.New("SMTP 认证失败：" + sanitizeNotifyError(err))
		}
	}
	if err := client.Mail(from); err != nil {
		return errors.New("SMTP 发件人被拒绝：" + sanitizeNotifyError(err))
	}
	for _, rcpt := range to {
		if err := client.Rcpt(rcpt); err != nil {
			return errors.New("SMTP 收件人被拒绝：" + sanitizeNotifyError(err))
		}
	}
	writer, err := client.Data()
	if err != nil {
		return errors.New("SMTP 开始发送失败：" + sanitizeNotifyError(err))
	}
	if _, err := writer.Write([]byte(msg.String())); err != nil {
		writer.Close()
		return errors.New("SMTP 写入邮件失败：" + sanitizeNotifyError(err))
	}
	if err := writer.Close(); err != nil {
		return errors.New("SMTP 发送邮件失败：" + sanitizeNotifyError(err))
	}
	_ = client.Quit()
	return nil
}

func sendChannelWithRetry(ctx context.Context, ch notifyChannel, payload notifyPayload) error {
	var err error
	for attempt := 0; attempt <= ch.Retries; attempt++ {
		if err = sendChannel(ctx, ch, payload); err == nil {
			return nil
		}
		if attempt < ch.Retries {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(time.Duration(attempt+1) * 400 * time.Millisecond):
			}
		}
	}
	return err
}

func testNotifyChannel(ctx context.Context, ch notifyChannel, clusterName string) error {
	if ch.Type == "feishu" && ch.Template == "" {
		return sendChannelWithRetry(ctx, ch, feishuSample(clusterName))
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	if ch.Type == "feishu" {
		now = time.Now().In(feishuZone).Format(feishuTimeLayout)
	}
	title := "【测试通知】infra-ops 监控告警渠道验证"
	content := strings.Join([]string{
		"这是一条来自 infra-ops 的测试通知。",
		"集群：" + clusterName,
		"时间：" + now,
		"收到此消息说明通知渠道配置可用。",
	}, "\n")
	if ch.Type == "email" {
		content = strings.ReplaceAll(content, "\n", "<br>")
	}
	payload := notifyPayload{
		Title: title, Content: content, Severity: "info", Status: "test", Cluster: clusterName,
		Alerts: []notifyAlert{{Status: "firing", Labels: map[string]string{"alertname": "TestNotification", "severity": "info"}, Annotations: map[string]string{"summary": title}}},
	}
	return sendChannelWithRetry(ctx, ch, payload)
}

func (v connection) channelsForRule(ctx context.Context, ruleID string) ([]notifyChannel, error) {
	channels, _, err := v.listChannels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]notifyChannel, 0, len(channels))
	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}
		if len(ch.RuleIDs) == 0 || containsString(ch.RuleIDs, ruleID) {
			out = append(out, ch)
		}
	}
	return out, nil
}

func containsString(list []string, item string) bool {
	for _, x := range list {
		if x == item {
			return true
		}
	}
	return false
}

// formatRate 将 B/s 自动转换为人类可读单位。
func formatRate(value float64) string {
	if value != value || value > 1e300 || value < -1e300 {
		return "—"
	}
	units := []string{"B/s", "KiB/s", "MiB/s", "GiB/s", "TiB/s"}
	v := value
	idx := 0
	for v >= 1024 && idx < len(units)-1 {
		v /= 1024
		idx++
	}
	return strconv.FormatFloat(v, 'f', 2, 64) + " " + units[idx]
}
