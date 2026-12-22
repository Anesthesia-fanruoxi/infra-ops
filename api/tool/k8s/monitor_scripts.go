package k8s

import "strconv"

// 套件内通知适配器与 kubelet 证书探针脚本（仅使用 Python 标准库，随 ConfigMap 下发）。
var notifyAdapterScript = `import base64, hashlib, hmac, json, os, smtplib, ssl, threading, time, urllib.parse, urllib.request
from datetime import datetime, timezone, timedelta
from email.mime.text import MIMEText
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DATA_DIR = os.environ.get("DATA_DIR", "/data")
CHANNELS_FILE = os.environ.get("CHANNELS_FILE", "/config/secret/channels.json")
CLUSTER_NAME = os.environ.get("CLUSTER_NAME", "Kubernetes 集群")
HISTORY_FILE = os.path.join(DATA_DIR, "history.jsonl")
NOTIFY_FILE = os.path.join(DATA_DIR, "notifications.jsonl")
STATE_FILE = os.path.join(DATA_DIR, "state.json")
LOCK = threading.Lock()
SEV_RANK = {"info": 1, "warning": 2, "critical": 3}
SEV_LABEL = {"critical": "严重告警", "warning": "警告", "info": "提示"}
BEIJING = timezone(timedelta(hours=8))


def now_iso():
    return datetime.now(timezone.utc).isoformat(timespec="seconds").replace("+00:00", "Z")


def load_state():
    try:
        with open(STATE_FILE, "r", encoding="utf-8") as f:
            data = json.load(f)
            if isinstance(data, dict):
                return data
    except Exception:
        pass
    return {}


def save_state(state):
    os.makedirs(DATA_DIR, exist_ok=True)
    tmp = STATE_FILE + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(state, f)
    os.replace(tmp, STATE_FILE)


def append_jsonl(path, item):
    os.makedirs(DATA_DIR, exist_ok=True)
    try:
        if os.path.getsize(path) > 5 * 1024 * 1024:
            os.replace(path, path + ".1")
    except OSError:
        pass
    with open(path, "a", encoding="utf-8") as f:
        f.write(json.dumps(item, ensure_ascii=False) + "\n")


def read_jsonl(path, limit):
    items = []
    for p in (path + ".1", path):
        try:
            with open(p, "r", encoding="utf-8") as f:
                for line in f:
                    line = line.strip()
                    if not line:
                        continue
                    try:
                        items.append(json.loads(line))
                    except Exception:
                        continue
        except OSError:
            continue
    if limit > 0 and len(items) > limit:
        items = items[-limit:]
    return items


def load_channels():
    try:
        with open(CHANNELS_FILE, "r", encoding="utf-8") as f:
            data = json.load(f)
        if isinstance(data, dict):
            data = data.get("channels", [])
        return data if isinstance(data, list) else []
    except Exception:
        return []


def derive_object(labels):
    pod = labels.get("pod", "")
    if pod:
        if labels.get("container"):
            return labels.get("namespace", "") + "/" + pod + "/" + labels["container"]
        return labels.get("namespace", "") + "/" + pod
    pvc = labels.get("persistentvolumeclaim", "")
    if pvc:
        return labels.get("namespace", "") + "/" + pvc
    for key in ("deployment", "statefulset", "daemonset"):
        if labels.get(key):
            return labels.get("namespace", "") + "/" + labels[key]
    if labels.get("node"):
        return labels["node"]
    if labels.get("job"):
        return labels["job"] + (" / " + labels["instance"] if labels.get("instance") else "")
    return labels.get("namespace", "") or "集群"


def sanitize(text):
    text = str(text or "")
    for token in ("http://", "https://"):
        while token in text:
            idx = text.find(token)
            end = idx
            while end < len(text) and not text[end].isspace() and text[end] not in "\"'":
                end += 1
            text = text[:idx] + "[地址已隐藏]" + text[end:]
    return text[:300]


def in_time_window(window, now):
    parts = str(window.get("start", "")).split(":")
    if len(parts) != 2:
        return True
    try:
        start = int(parts[0]) * 60 + int(parts[1])
        parts = str(window.get("end", "")).split(":")
        end = int(parts[0]) * 60 + int(parts[1])
    except Exception:
        return True
    if start == end:
        return True
    cur = now.hour * 60 + now.minute
    if start < end:
        return start <= cur < end
    return cur >= start or cur < end


def render_message(channel, alert):
    labels = alert.get("labels") or {}
    annotations = alert.get("annotations") or {}
    status = str(alert.get("status", "firing")).lower()
    severity = str(labels.get("severity", "warning"))
    summary = annotations.get("summary") or labels.get("rule_name") or labels.get("alertname") or "监控告警"
    resolved = status == "resolved"
    title = ("【已恢复】" if resolved else "【" + SEV_LABEL.get(severity, severity) + "】") + summary
    started = alert.get("startsAt") or now_iso()
    try:
        if channel.get("type") == "feishu":
            started = card_time(started) or started
        else:
            started = datetime.fromisoformat(started.replace("Z", "+00:00")).astimezone().strftime("%Y-%m-%d %H:%M:%S")
    except Exception:
        pass
    values = {
        "title": title,
        "name": labels.get("rule_name") or labels.get("alertname") or "",
        "severity": SEV_LABEL.get(severity, severity),
        "status": "已恢复" if resolved else "触发中",
        "cluster": CLUSTER_NAME,
        "object": derive_object(labels),
        "value": annotations.get("value", "—"),
        "threshold": annotations.get("threshold", "—"),
        "duration": annotations.get("duration", "—"),
        "time": started,
        "summary": summary,
        "description": annotations.get("description", ""),
    }
    template = channel.get("template") or ""
    if template:
        text = template
        for key, val in values.items():
            text = text.replace("{{" + key + "}}", str(val))
        return title, text
    lines = [
        title,
        "集群：" + CLUSTER_NAME,
        "对象：" + values["object"],
        "当前值：" + str(values["value"]),
        "告警阈值：" + str(values["threshold"]),
        "持续时间：" + str(values["duration"]),
        "发生时间：" + started,
        "状态：" + values["status"],
    ]
    if values["description"]:
        lines.append("说明：" + values["description"])
    return title, "\n".join(lines)


def http_post_json(url, payload, timeout=8):
    data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
    req = urllib.request.Request(url, data=data, method="POST", headers={"Content-Type": "application/json; charset=utf-8"})
    ctx = ssl.create_default_context()
    with urllib.request.urlopen(req, timeout=timeout, context=ctx) as resp:
        return resp.status, resp.read(65536).decode("utf-8", "replace")


def card_line(text):
    return {"tag":"div", "text":{"tag":"plain_text", "content":text}}


def card_time(stamp):
    try:
        t = datetime.fromisoformat(stamp.replace("Z", "+00:00"))
        if t.tzinfo is None:
            t = t.replace(tzinfo=timezone.utc)
        return t.astimezone(BEIJING).strftime("%Y-%m-%d %H:%M:%S UTC+8")
    except (ValueError, TypeError, AttributeError):
        return ""


def feishu_elements(alerts, resolved):
    common = alerts[0].get("annotations") or {}
    values = {"集群":CLUSTER_NAME, "状态":"已恢复" if resolved else "触发中",
              "告警阈值":common.get("threshold"), "持续时间":common.get("duration")}
    elements = []
    for row in ` + feishuRows + `:
        fields = []
        for key in row:
            value = values.get(key)
            display = "—" if value is None or value == "" else str(value)[:300]
            fields.append({"is_short":True, "text":{"tag":"plain_text","content":key+"　"+display}})
        elements.append({"tag":"div","fields":fields})
    groups = {}
    pods, namespaces, starts = set(), set(), []
    description = common.get("description")
    shared = all((a.get("annotations") or {}).get("description") == description for a in alerts)
    for alert in alerts:
        labels = alert.get("labels") or {}
        obj = derive_object(labels)
        ns, pod = labels.get("namespace"), labels.get("pod")
        if ns:
            namespaces.add(ns)
        if pod:
            pods.add((ns, pod))
        group = next((labels[k] for k in ("service","deployment","statefulset","daemonset","container","job") if labels.get(k)), "对象明细")
        a = alert.get("annotations") or {}
        value = a.get("value")
        value = "—" if value is None or value == "" else str(value)[:120]
        detail = ["当前值　" + value]
        for key, label in [("startsAt","触发"),("endsAt","恢复")]:
            stamp = alert.get(key)
            if not stamp or (key == "endsAt" and not resolved):
                continue
            local = card_time(stamp)
            if key == "startsAt" and local:
                starts.append(local)
            detail.append(label + " " + (local or str(stamp)[:40]))
        line = obj[:600] + "\n" + "　·　".join(detail)
        if not shared and a.get("description"):
            line += "\n" + str(a["description"])[:500]
        groups.setdefault(group, []).append(card_line(line))
    if len(alerts) > 1:
        stats = [("影响范围", f"{len(pods)} 个 Pod" if pods else f"{len(alerts)} 个对象")]
        if namespaces:
            stats.append(("命名空间", str(len(namespaces))))
        if starts:
            stats.append(("首次触发 · UTC+8", min(starts)[:19]))
        elements.insert(0, {"tag":"column_set","flex_mode":"none","background_style":"grey",
            "columns":[{"tag":"column","width":"weighted","weight":2 if key.startswith("首次") else 1,
                        "elements":[{"tag":"markdown","content":key+"\n**"+value+"**","text_align":"center"}]}
                       for key,value in stats]})
        for name, lines in sorted(groups.items(), key=lambda item: -len(item[1])):
            panel = json.loads(` + strconv.Quote(feishuPanel) + `)
            panel["header"]["title"]["content"] = f"{name[:120]}　·　{len(lines)} 条"
            panel["elements"] = lines
            elements.append(panel)
    else:
        elements.extend([{"tag":"hr"}, next(iter(groups.values()))[0]])
    if shared and description:
        elements.extend([{"tag":"hr"},{"tag":"note","elements":[{"tag":"plain_text","content":str(description)[:500]}]}])
    return elements


def robot_message(channel, title, text, payload):
    kind = channel["type"]
    custom = bool(channel.get("template"))
    if kind == "feishu":
        resolved = payload.get("status") == "resolved"
        color = "green" if resolved else {"critical":"red", "warning":"orange"}.get(payload.get("severity"), "blue")
        if custom:
            text = text.replace("\r\n", "\n").removeprefix(title + "\n")
        if custom and text.strip() and text.strip() != title:
            elements = [card_line(text[:2000])]
        else:
            elements = feishu_elements(payload["alerts"], resolved)
        return {"msg_type":"interactive", "card":{
            "header":{"template":color,"title":{"tag":"plain_text","content":title[:180]}},
            "elements":elements}}
    if not custom:
        text = text.removeprefix(title + "\n")
    title = title[:180]
    if not custom:
        def clean(s):
            return s.replace("<", "＜").replace(">", "＞").replace("[", "［").replace("]", "］").replace("*", "＊")
        head = "### " + clean(title)
        if kind == "wecom":
            color = "info" if payload.get("status") == "resolved" else "warning"
            head = '**<font color="' + color + '">' + clean(title) + '</font>**'
        rows = [head]
        for line in text.splitlines():
            key, sep, value = clean(line).partition("：")
            rows.append("> **" + key + "**　" + value if sep else "> " + key)
        text = "\n\n".join(rows)
    text = text.encode("utf-8")[:4000].decode("utf-8","ignore")
    data = {"title":title,"text":text} if kind == "dingtalk" else {"content":text}
    return {"msgtype":"markdown","markdown":data}


def send_channel(channel, title, text, payload):
    kind = channel.get("type")
    if kind == "dingtalk":
        url = channel.get("webhook", "")
        secret = channel.get("secret", "")
        if secret:
            ts = str(int(time.time() * 1000))
            sign_data = (ts + "\n" + secret).encode("utf-8")
            sign = urllib.parse.quote_plus(base64.b64encode(hmac.new(secret.encode("utf-8"), sign_data, hashlib.sha256).digest()))
            url += ("&" if "?" in url else "?") + "timestamp=" + ts + "&sign=" + sign
        status, body = http_post_json(url, robot_message(channel,title,text,payload))
        reply = json.loads(body or "{}")
        if status >= 300 or int(reply.get("errcode", 0)) != 0:
            raise RuntimeError("钉钉机器人返回错误：" + str(reply.get("errmsg", status)))
        return
    if kind == "wecom":
        status, body = http_post_json(channel.get("webhook", ""), robot_message(channel,title,text,payload))
        reply = json.loads(body or "{}")
        if status >= 300 or int(reply.get("errcode", 0)) != 0:
            raise RuntimeError("企业微信机器人返回错误：" + str(reply.get("errmsg", status)))
        return
    if kind == "feishu":
        url = channel.get("webhook", "")
        endpoint = urllib.parse.urlsplit(url)
        if endpoint.hostname == "open.feishu.cn" and urllib.parse.unquote(endpoint.path).startswith("/open-apis/bot/hook/"):
            raise RuntimeError("飞书旧版 Webhook 仅支持纯文本，请改用包含 /bot/v2/hook/ 的机器人地址")
        ts = str(int(time.time()))
        secret = channel.get("secret", "")
        body = robot_message(channel,title,text,payload)
        if secret:
            sign = base64.b64encode(hmac.new((ts + "\n" + secret).encode("utf-8"), digestmod=hashlib.sha256).digest()).decode("utf-8")
            body["timestamp"] = ts
            body["sign"] = sign
        status, resp_body = http_post_json(url, body)
        reply = json.loads(resp_body or "{}")
        if not isinstance(reply, dict) or (reply.get("code") is None and reply.get("StatusCode") is None):
            raise RuntimeError("未收到有效的飞书机器人响应，无法确认卡片发送结果")
        code = int(reply.get("code") or 0) or int(reply.get("StatusCode") or 0)
        if status >= 300 or code:
            raise RuntimeError("飞书机器人返回错误：" + str(reply.get("msg") or reply.get("StatusMessage") or code or status))
        return body["msg_type"]
    if kind == "email":
        message = MIMEText(text, "plain", "utf-8")
        message["Subject"] = title
        message["From"] = channel.get("from", "")
        message["To"] = ", ".join(channel.get("to") or [])
        host = channel.get("smtpHost", "")
        port = int(channel.get("smtpPort") or 587)
        use_tls = bool(channel.get("useTLS"))
        if use_tls and port == 465:
            server = smtplib.SMTP_SSL(host, port, timeout=10, context=ssl.create_default_context())
        else:
            server = smtplib.SMTP(host, port, timeout=10)
            if use_tls:
                try:
                    server.starttls(context=ssl.create_default_context())
                except smtplib.SMTPNotSupportedError:
                    pass
        try:
            if channel.get("smtpUser"):
                server.login(channel["smtpUser"], channel.get("smtpPass", ""))
            server.sendmail(channel.get("from", ""), channel.get("to") or [], message.as_string())
        finally:
            try:
                server.quit()
            except Exception:
                pass
        return
    if kind == "webhook":
        payload = {
            "title": title,
            "content": text,
            "text": text,
            "severity": payload.get("severity", ""),
            "status": payload.get("status", ""),
            "cluster": CLUSTER_NAME,
            "alerts": payload.get("alerts", []),
            "timestamp": now_iso(),
        }
        status, body = http_post_json(channel.get("webhook", ""), payload)
        if status >= 300:
            raise RuntimeError("Webhook 返回 HTTP " + str(status))
        return
    raise RuntimeError("不支持的通知渠道类型：" + str(kind))


def record_notification(channel, alerts, title, ok, error, message_type):
    alert = alerts[0]
    labels = alert.get("labels") or {}
    item = {
        "time": now_iso(),
        "channelId": channel.get("id", ""),
        "channelName": channel.get("name", ""),
        "channelType": channel.get("type", ""),
        "status": "success" if ok else "failed",
        "error": sanitize(error) if not ok else "",
        "title": title,
        "fingerprint": alert.get("fingerprint", ""),
        "startsAt": alert.get("startsAt", ""),
        "ruleName": labels.get("rule_name") or labels.get("alertname") or "",
        "severity": labels.get("severity", ""),
        "object": derive_object(labels),
    }
    item["eventStatus"] = alert.get("status", "firing")
    if message_type:
        item["messageType"] = message_type
    if len(alerts) > 1:
        item["members"] = [{"fingerprint":a.get("fingerprint",""), "startsAt":a.get("startsAt",""),
                            "object":derive_object(a.get("labels") or {}),
                            "value":str((a.get("annotations") or {}).get("value","—"))[:120]} for a in alerts]
    with LOCK:
        append_jsonl(NOTIFY_FILE, item)


def process_alerts(alerts):
    channels = load_channels()
    if not channels:
        return
    groups = {}
    for alert in alerts:
        labels = alert.get("labels") or {}
        annotations = alert.get("annotations") or {}
        status = str(alert.get("status", "firing")).lower()
        severity = labels.get("severity", "warning")
        fingerprint = alert.get("fingerprint") or hashlib.sha256(json.dumps(labels, sort_keys=True).encode()).hexdigest()
        alert["fingerprint"] = fingerprint
        starts_at = alert.get("startsAt", "")
        rule_id = labels.get("rule_id", "")
        event_status = "resolved" if status == "resolved" else "firing"
        key = fingerprint + "|" + starts_at
        # 历史：状态变化或每小时记录一次，避免重复通知把历史刷满
        with LOCK:
            state = load_state()
            hist_key = "hist:" + key
            last_hist = state.get(hist_key, {})
            should_log = last_hist.get("status") != event_status or (time.time() - float(last_hist.get("time", 0)) > 3600)
            if should_log:
                append_jsonl(HISTORY_FILE, {
                    "time": now_iso(),
                    "status": event_status,
                    "fingerprint": fingerprint,
                    "labels": labels,
                    "annotations": annotations,
                    "startsAt": starts_at,
                    "endsAt": alert.get("endsAt", ""),
                    "ruleId": rule_id,
                    "value": annotations.get("value", ""),
                    "threshold": annotations.get("threshold", ""),
                    "object": derive_object(labels),
                })
                state[hist_key] = {"status": event_status, "time": time.time()}
                save_state(state)
        for channel in channels:
            if not channel.get("enabled", False):
                continue
            if SEV_RANK.get(severity, 0) < SEV_RANK.get(channel.get("minSeverity", "warning"), 2):
                continue
            rule_ids = channel.get("ruleIds") or []
            if rule_ids and rule_id not in rule_ids:
                continue
            channel_ids = [x.strip() for x in str(labels.get("channel_ids", "")).split(",") if x.strip()]
            if channel_ids and str(channel.get("id", "")) not in channel_ids:
                continue
            if event_status == "resolved" and not channel.get("sendResolved", True):
                continue
            now = datetime.now()
            window = {"start": channel.get("timeStart", "00:00"), "end": channel.get("timeEnd", "23:59")}
            if not in_time_window(window, now):
                continue
            repeat = max(1, int(channel.get("repeatMinutes") or 60))
            state_key = "send:" + str(channel.get("id", "")) + "|" + key
            with LOCK:
                state = load_state()
                previous = state.get(state_key, {})
                last = float(previous.get("time", 0))
                if event_status == "firing" and previous.get("status") == "firing" and (time.time() - last) < repeat * 60:
                    continue
            # Only aggregate default Feishu cards. Keep custom bodies and other protocols per alert.
            rule = rule_id or labels.get("alertname")
            group = (channel.get("id"), rule, severity, event_status, annotations.get("threshold"), annotations.get("duration"))
            if channel.get("type") != "feishu" or channel.get("template") or not rule:
                group += (key,)
            _, pending = groups.setdefault(group, (channel, {}))
            pending[state_key] = alert

    for group, (channel, pending) in groups.items():
        entries = list(pending.items())
        for offset in range(0, len(entries), 10):
            deliver(channel, group[2], group[3], entries[offset:offset+10])


def deliver(channel, severity, event_status, entries):
    alerts = [a for _, a in entries]
    first = alerts[0]
    payload = {"severity": severity, "status": event_status, "alerts": alerts}
    if channel.get("type") == "feishu" and not channel.get("template"):
        # 默认卡片直接使用结构化告警，避免将含标题的纯文本正文再次拼入卡片。
        text = ""
        labels = first.get("labels") or {}
        name = labels.get("rule_name") or labels.get("alertname") or "监控告警"
        prefix = "已恢复" if event_status == "resolved" else SEV_LABEL.get(severity, "告警")
        title = f"【{prefix}】{name[:140]}"
        if len(alerts) > 1:
            title += f" · {len(alerts)} 个对象"
            # Leave room for the webhook signature and envelope.
            card = robot_message(channel, title, text, payload)
            if len(json.dumps(card, ensure_ascii=False).encode("utf-8")) > 16000:
                mid = len(entries) // 2
                deliver(channel, severity, event_status, entries[:mid])
                deliver(channel, severity, event_status, entries[mid:])
                return
    else:
        title, text = render_message(channel, first)
    ok = False
    err = ""
    message_type = None
    retries = max(0, min(5, int(channel.get("retries") or 0)))
    for attempt in range(retries + 1):
        try:
            message_type = send_channel(channel, title, text, payload)
            ok = True
            break
        except Exception as exc:
            err = str(exc)
            if attempt < retries:
                time.sleep(0.8 * (attempt + 1))
    record_notification(channel, alerts, title, ok, err, message_type)
    if ok:
        with LOCK:
            state = load_state()
            for state_key, _ in entries:
                if event_status == "resolved":
                    state.pop(state_key, None)
                else:
                    state[state_key] = {"time": time.time(), "status": "firing"}
            save_state(state)


class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def send_json(self, code, payload):
        data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        parsed = urllib.parse.urlparse(self.path)
        if parsed.path == "/healthz":
            self.send_json(200, {"ok": True})
            return
        query = urllib.parse.parse_qs(parsed.query)
        limit = 300
        try:
            limit = int((query.get("limit") or ["300"])[0])
        except Exception:
            pass
        if parsed.path == "/history":
            self.send_json(200, {"items": read_jsonl(HISTORY_FILE, min(max(limit, 1), 2000))})
            return
        if parsed.path == "/notifications":
            self.send_json(200, {"feishuCardVersion":` + strconv.Itoa(feishuCardVersion) + `,"items": read_jsonl(NOTIFY_FILE, min(max(limit, 1), 2000))})
            return
        self.send_json(404, {"error": "not found"})

    def do_POST(self):
        parsed = urllib.parse.urlparse(self.path)
        if parsed.path != "/webhook":
            self.send_json(404, {"error": "not found"})
            return
        try:
            length = int(self.headers.get("Content-Length") or 0)
            if length <= 0 or length > 2 * 1024 * 1024:
                raise ValueError("invalid length")
            payload = json.loads(self.rfile.read(length).decode("utf-8"))
            alerts = payload.get("alerts") or []
            if not isinstance(alerts, list):
                alerts = []
        except Exception as exc:
            self.send_json(400, {"error": str(exc)})
            return
        self.send_json(200, {"ok": True, "accepted": len(alerts)})
        if alerts:
            threading.Thread(target=process_alerts, args=(alerts,), daemon=True).start()


if __name__ == "__main__":
    os.makedirs(DATA_DIR, exist_ok=True)
    server = ThreadingHTTPServer(("0.0.0.0", 8080), Handler)
    server.serve_forever()
`

const certProberScript = `import datetime, json, os, socket, ssl, sys, time, urllib.request

API_URL = os.environ.get("API_URL", "https://kubernetes.default.svc")
IMPORT_URL = os.environ.get("VM_IMPORT_URL", "http://vmsingle:8428/api/v1/import/prometheus")
TOKEN_FILE = "/var/run/secrets/kubernetes.io/serviceaccount/token"
CA_FILE = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
INTERVAL = int(os.environ.get("PROBE_INTERVAL", "300"))


def read_tlv(data, pos):
    if pos + 2 > len(data):
        raise ValueError("short DER")
    tag = data[pos]
    pos += 1
    length = data[pos]
    pos += 1
    if length & 0x80:
        count = length & 0x7F
        if count == 0 or count > 4 or pos + count > len(data):
            raise ValueError("bad length")
        length = int.from_bytes(data[pos:pos + count], "big")
        pos += count
    if pos + length > len(data):
        raise ValueError("truncated DER")
    return tag, data[pos:pos + length], pos + length


def parse_time(tag, value):
    text = value.decode("ascii")
    if tag == 0x17:
        year = int(text[:2])
        year += 2000 if year < 50 else 1900
        rest = text[2:]
        return datetime.datetime(year, int(rest[0:2]), int(rest[2:4]), int(rest[4:6]), int(rest[6:8]), int(rest[8:10]), tzinfo=datetime.timezone.utc)
    if tag == 0x18:
        return datetime.datetime(int(text[0:4]), int(text[4:6]), int(text[6:8]), int(text[8:10]), int(text[10:12]), int(text[12:14]), tzinfo=datetime.timezone.utc)
    raise ValueError("unsupported time tag")


def cert_not_after(der):
    tag, top, _ = read_tlv(der, 0)
    if tag != 0x30:
        raise ValueError("not a certificate")
    pos = 0
    tag, tbs, _ = read_tlv(top, pos)
    if tag != 0x30:
        raise ValueError("missing tbsCertificate")
    pos = 0
    while pos < len(tbs):
        tag, value, next_pos = read_tlv(tbs, pos)
        pos = next_pos
        if tag != 0x30:
            continue
        # validity ::= SEQUENCE { notBefore Time, notAfter Time }
        try:
            t1, v1, p1 = read_tlv(value, 0)
            if t1 not in (0x17, 0x18):
                continue
            t2, v2, _ = read_tlv(value, p1)
            if t2 not in (0x17, 0x18):
                continue
            return parse_time(t2, v2)
        except Exception:
            continue
    raise ValueError("validity not found")


def list_nodes():
    token = open(TOKEN_FILE).read().strip()
    ctx = ssl.create_default_context(cafile=CA_FILE)
    req = urllib.request.Request(API_URL + "/api/v1/nodes", headers={"Authorization": "Bearer " + token})
    with urllib.request.urlopen(req, timeout=10, context=ctx) as resp:
        data = json.loads(resp.read().decode("utf-8"))
    nodes = []
    for item in data.get("items", []):
        name = item.get("metadata", {}).get("name", "")
        ip = ""
        for addr in item.get("status", {}).get("addresses", []):
            if addr.get("type") == "InternalIP":
                ip = addr.get("address", "")
                break
        if not ip:
            for addr in item.get("status", {}).get("addresses", []):
                if addr.get("type") == "ExternalIP":
                    ip = addr.get("address", "")
                    break
        if name:
            nodes.append((name, ip))
    return nodes


def probe_node(ip):
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE
    with socket.create_connection((ip, 10250), timeout=5) as sock:
        with ctx.wrap_socket(sock, server_hostname=ip) as tls:
            der = tls.getpeercert(binary_form=True)
    if not der:
        raise ValueError("empty certificate")
    return cert_not_after(der)


def run_once():
    lines = []
    now_ms = int(time.time() * 1000)
    for name, ip in list_nodes():
        if not ip:
            lines.append('kubelet_cert_probe_success{node="%s"} 0 %d' % (name, now_ms))
            continue
        try:
            expiry = probe_node(ip)
            lines.append('kubelet_cert_expiry_timestamp_seconds{node="%s"} %d %d' % (name, int(expiry.timestamp()), now_ms))
            lines.append('kubelet_cert_probe_success{node="%s"} 1 %d' % (name, now_ms))
        except Exception as exc:
            lines.append('kubelet_cert_probe_success{node="%s"} 0 %d' % (name, now_ms))
            print("probe", name, ip, exc, flush=True)
    if not lines:
        return
    req = urllib.request.Request(IMPORT_URL, data=("\n".join(lines) + "\n").encode("utf-8"), method="POST", headers={"Content-Type": "text/plain"})
    with urllib.request.urlopen(req, timeout=10) as resp:
        resp.read()


def volume_metric(kind):
    import urllib.parse
    query = 'last_over_time(kubelet_volume_stats_%s_bytes{namespace="infra-ops-addons",persistentvolumeclaim="vm-data"}[2m])' % kind
    url = "http://vmsingle:8428/api/v1/query?" + urllib.parse.urlencode({"query": query})
    with urllib.request.urlopen(url, timeout=8) as r:
        values = json.load(r)["data"]["result"]
    if len(values) != 1:
        raise ValueError("missing or ambiguous PVC metric: " + kind)
    return int(float(values[0]["value"][1]))


def expand_vm():
    import re, math
    limit = int(os.environ.get("VM_EXPAND_MAX_GI", "0"))
    if not limit:
        return
    cap = volume_metric("capacity")
    available = volume_metric("available")
    if cap <= 0 or available < 0 or available > cap * 0.2:
        return
    url = API_URL + "/api/v1/namespaces/infra-ops-addons/persistentvolumeclaims/vm-data"
    headers = {"Authorization": "Bearer " + open(TOKEN_FILE).read().strip()}
    tls = ssl.create_default_context(cafile=CA_FILE)
    with urllib.request.urlopen(urllib.request.Request(url, headers=headers), context=tls, timeout=10) as r:
        claim = json.load(r)
    meta, status = claim["metadata"], claim["status"]
    if meta.get("deletionTimestamp") or status["phase"] != "Bound" or status.get("conditions"):
        return
    if meta.get("labels", {}).get("app.kubernetes.io/managed-by") != "infra-ops":
        return
    if time.time() - float(meta.get("annotations", {}).get("infra-ops.io/last-expand", "0")) < 3600:
        return
    def gib(q):
        m = re.fullmatch("([0-9]+)(Ki|Mi|Gi|Ti|)", q)
        if not m:
            raise ValueError("unsupported PVC quantity")
        return int(m[1]) * {"Ki":2**10, "Mi":2**20, "Gi":2**30, "Ti":2**40, "":1}[m[2]] / 2**30
    current = gib(status["capacity"]["storage"])
    if current != gib(claim["spec"]["resources"]["requests"]["storage"]) or current >= limit:
        return
    # Reject stale readings or shared filesystem totals unrelated to this claim.
    if not current * 0.9 <= cap / 2**30 <= current * 1.01:
        print("vm-data capacity differs from PVC, skipping resize", flush=True)
        return
    target = min(limit, math.ceil(current * 1.5))
    patch = {"metadata":{"resourceVersion":meta["resourceVersion"],"annotations":{"infra-ops.io/last-expand":str(int(time.time()))}},
             "spec":{"resources":{"requests":{"storage":str(target)+"Gi"}}}}
    headers["Content-Type"] = "application/merge-patch+json"
    req = urllib.request.Request(url, data=json.dumps(patch).encode(), headers=headers, method="PATCH")
    with urllib.request.urlopen(req, context=tls, timeout=10) as r:
        print("vm-data expansion requested", target, "Gi", flush=True)


if __name__ == "__main__":
    while True:
        try:
            run_once()
        except Exception as exc:
            print("probe cycle failed:", exc, flush=True)
        try:
            expand_vm()
        except Exception as exc:
            print("vm-data expansion check failed:", exc, flush=True)
        time.sleep(INTERVAL)
`

const alertmanagerConfig = `global:
  resolve_timeout: 5m
route:
  receiver: infra-ops-adapter
  group_by: ['rule_id', 'alertname', 'severity']
  group_wait: 15s
  group_interval: 1m
  repeat_interval: 5m
receivers:
- name: infra-ops-adapter
  webhook_configs:
  - url: http://notify-adapter:8080/webhook
    send_resolved: true
`
