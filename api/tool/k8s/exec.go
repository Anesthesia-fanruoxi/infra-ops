package k8s

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"

	"infra-ops/common/resp"
)

// 容器交互终端（K8s exec）。
//
// 浏览器 <-> 本进程：GET /api/k8s/:id/exec/stream 走 SSE 输出（桌面端经 Wails 事件桥），
// POST /api/k8s/:id/exec/input|resize 提交输入与窗口尺寸。
// 本进程 <-> API Server：client-go remotecommand 的 SPDY exec（K8s 1.27 不支持 WebSocket exec）。
var execSessionsMu sync.Mutex
var execSessions = map[string]*execSession{}

type execSession struct {
	id        string
	clusterID string
	input     chan []byte
	size      *termSizeQueue
	done      chan struct{}
	once      sync.Once
	createdAt time.Time
}

func (s *execSession) close() {
	s.once.Do(func() {
		close(s.done)
		s.size.close()
	})
}

type termSizeQueue struct {
	mu     sync.Mutex
	ch     chan remotecommand.TerminalSize
	closed chan struct{}
	once   sync.Once
}

func newTermSizeQueue(cols, rows int) *termSizeQueue {
	q := &termSizeQueue{ch: make(chan remotecommand.TerminalSize, 1), closed: make(chan struct{})}
	q.push(cols, rows)
	return q
}

func (q *termSizeQueue) push(cols, rows int) {
	if cols <= 0 || rows <= 0 {
		return
	}
	if cols > 1000 {
		cols = 1000
	}
	if rows > 1000 {
		rows = 1000
	}
	s := remotecommand.TerminalSize{Width: uint16(cols), Height: uint16(rows)}
	// 只保留最新尺寸：旧尺寸被挤掉即可，阻塞会卡住输入请求
	select {
	case q.ch <- s:
	default:
		select {
		case <-q.ch:
		default:
		}
		select {
		case q.ch <- s:
		default:
		}
	}
}

func (q *termSizeQueue) Next() *remotecommand.TerminalSize {
	select {
	case s := <-q.ch:
		return &s
	case <-q.closed:
		return nil
	}
}

func (q *termSizeQueue) close() {
	q.once.Do(func() { close(q.closed) })
}

// chanReader 把异步输入通道包装成 exec 的 Stdin；会话结束时返回 EOF/ctx 错误。
type chanReader struct {
	ch   chan []byte
	done chan struct{}
	cur  []byte
}

func (r *chanReader) Read(p []byte) (int, error) {
	for len(r.cur) == 0 {
		select {
		case b := <-r.ch:
			r.cur = b
		case <-r.done:
			return 0, io.EOF
		}
	}
	n := copy(p, r.cur)
	r.cur = r.cur[n:]
	return n, nil
}

type sseOutputWriter struct {
	send func(event string, data any)
}

func (w *sseOutputWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		w.send("output", base64.StdEncoding.EncodeToString(p))
	}
	return len(p), nil
}

func newExecID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func registerExecSession(s *execSession) error {
	execSessionsMu.Lock()
	defer execSessionsMu.Unlock()
	if len(execSessions) >= 64 {
		return errors.New("终端会话过多，请先关闭不用的终端")
	}
	execSessions[s.id] = s
	return nil
}

func getExecSession(id string) *execSession {
	execSessionsMu.Lock()
	defer execSessionsMu.Unlock()
	return execSessions[id]
}

func dropExecSession(id string) {
	execSessionsMu.Lock()
	delete(execSessions, id)
	execSessionsMu.Unlock()
}

// restConfig 把已校验的连接参数转成 client-go 的 rest.Config（TLS 配置与普通请求保持同口径）。
func (v connection) restConfig() (*rest.Config, error) {
	u, err := url.Parse(v.Server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("需要有效的 HTTPS API Server 地址")
	}
	cfg := &rest.Config{Host: v.Server, BearerToken: v.Token}
	if v.CA != "" {
		pem, err := base64.StdEncoding.DecodeString(v.CA)
		if err != nil || len(pem) == 0 {
			return nil, errors.New("CA 证书无效")
		}
		cfg.TLSClientConfig.CAData = pem
	}
	if v.Cert != "" || v.Key != "" {
		cert, err1 := base64.StdEncoding.DecodeString(v.Cert)
		key, err2 := base64.StdEncoding.DecodeString(v.Key)
		if err1 != nil || err2 != nil || len(cert) == 0 || len(key) == 0 {
			return nil, errors.New("客户端证书或私钥无效")
		}
		cfg.TLSClientConfig.CertData = cert
		cfg.TLSClientConfig.KeyData = key
	}
	return cfg, nil
}

// execURL 组装 /api/v1/namespaces/{ns}/pods/{pod}/exec 的升级地址。
func execURL(server, ns, pod, container string, command []string, tty bool) (*url.URL, error) {
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("需要有效的 HTTPS API Server 地址")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/namespaces/" + ns + "/pods/" + pod + "/exec"
	q := url.Values{}
	q.Set("container", container)
	q.Set("stdin", "true")
	q.Set("stdout", "true")
	q.Set("stderr", "true")
	if tty {
		q.Set("tty", "true")
	} else {
		q.Set("tty", "false")
	}
	for _, c := range command {
		q.Add("command", c)
	}
	u.RawQuery = q.Encode()
	return u, nil
}

func friendlyExecError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(err.Error())
	if strings.Contains(msg, "executable file not found") || strings.Contains(msg, "no such file or directory") {
		return errors.New("容器内未找到可执行程序（镜像可能缺少 shell 或 tar/sh 工具）")
	}
	if strings.Contains(msg, "context canceled") || strings.Contains(msg, "context deadline exceeded") {
		return errors.New("会话已中断")
	}
	return errors.New(msg)
}

func sseEvent(c *gin.Context, writeMu *sync.Mutex, event string, data any) {
	b, _ := json.Marshal(data)
	writeMu.Lock()
	fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, b)
	c.Writer.Flush()
	writeMu.Unlock()
}

// stream 统一承接 /:id/:kind/stream：
// logs=日志流，exec=容器交互终端，file=容器文件下载。
func (h handler) stream(c *gin.Context) {
	switch c.Param("kind") {
	case "monitor":
		h.monitorStream(c)
	case "watch":
		h.watchRuntime(c)
	case "logs":
		h.logStream(c)
	case "exec":
		h.execStream(c)
	case "file":
		h.fileDownload(c)
	default:
		resp.Fail(c, 400, "不支持的流式资源")
	}
}

// execStream 打开容器交互终端（SSE 输出）。
func (h handler) execStream(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	var writeMu sync.Mutex
	send := func(event string, data any) { sseEvent(c, &writeMu, event, data) }

	ns, pod, container := strings.TrimSpace(c.Query("ns")), strings.TrimSpace(c.Query("pod")), strings.TrimSpace(c.Query("container"))
	if !valid.MatchString(ns) || !valid.MatchString(pod) || !valid.MatchString(container) {
		sseEvent(c, &writeMu, "fault", "终端参数无效")
		return
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		sseEvent(c, &writeMu, "fault", err.Error())
		return
	}
	shell := strings.TrimSpace(c.Query("shell"))
	if shell == "" || shell == "auto" {
		shell = detectContainerShell(c.Request.Context(), v, ns, pod, container)
	} else if !allowedShells[shell] {
		sseEvent(c, &writeMu, "fault", "不支持的 Shell："+shell)
		return
	}
	rc, err := v.restConfig()
	if err != nil {
		sseEvent(c, &writeMu, "fault", err.Error())
		return
	}
	target, err := execURL(v.Server, ns, pod, container, []string{shell}, true)
	if err != nil {
		sseEvent(c, &writeMu, "fault", err.Error())
		return
	}
	id, err := newExecID()
	if err != nil {
		sseEvent(c, &writeMu, "fault", "无法创建终端会话")
		return
	}
	cols, _ := strconv.Atoi(c.Query("cols"))
	rows, _ := strconv.Atoi(c.Query("rows"))
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	sess := &execSession{
		id:        id,
		clusterID: c.Param("id"),
		input:     make(chan []byte, 256),
		size:      newTermSizeQueue(cols, rows),
		done:      make(chan struct{}),
		createdAt: time.Now(),
	}
	if err := registerExecSession(sess); err != nil {
		sseEvent(c, &writeMu, "fault", err.Error())
		return
	}
	defer func() {
		sess.close()
		dropExecSession(id)
		cancel()
	}()

	executor, err := remotecommand.NewSPDYExecutor(rc, "POST", target)
	if err != nil {
		sseEvent(c, &writeMu, "fault", "无法创建终端执行器："+err.Error())
		return
	}
	sseEvent(c, &writeMu, "connected", gin.H{"session": id, "shell": shell})
	out := &sseOutputWriter{send: send}
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin:             &chanReader{ch: sess.input, done: sess.done},
		Stdout:            out,
		Stderr:            out,
		Tty:               true,
		TerminalSizeQueue: sess.size,
	})
	if ctx.Err() != nil {
		// 客户端主动关闭（关闭抽屉/断线）不算失败
		return
	}
	if err != nil {
		sseEvent(c, &writeMu, "fault", friendlyExecError(err).Error())
		return
	}
	sseEvent(c, &writeMu, "ended", true)
}

func (h handler) execInput(c *gin.Context) (any, error) {
	var in struct {
		Session string `json:"session"`
		Data    string `json:"data"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || strings.TrimSpace(in.Session) == "" || in.Data == "" {
		return nil, errors.New("缺少终端会话或输入数据")
	}
	if len(in.Data) > 2<<20 {
		return nil, errors.New("单次终端输入过大")
	}
	data, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil {
		return nil, errors.New("终端输入格式错误")
	}
	sess := getExecSession(in.Session)
	if sess == nil {
		return nil, errors.New("终端会话已结束，请重连")
	}
	if sess.clusterID != c.Param("id") {
		return nil, errors.New("终端会话与集群不匹配")
	}
	select {
	case sess.input <- data:
		return true, nil
	case <-sess.done:
		return nil, errors.New("终端会话已结束，请重连")
	default:
		return nil, errors.New("终端输入过快，请稍后重试")
	}
}

func (h handler) execResize(c *gin.Context) (any, error) {
	var in struct {
		Session string `json:"session"`
		Cols    int    `json:"cols"`
		Rows    int    `json:"rows"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || strings.TrimSpace(in.Session) == "" {
		return nil, errors.New("缺少终端会话")
	}
	if in.Cols <= 0 || in.Rows <= 0 || in.Cols > 1000 || in.Rows > 1000 {
		return nil, errors.New("终端尺寸无效")
	}
	sess := getExecSession(in.Session)
	if sess == nil {
		return nil, errors.New("终端会话已结束，请重连")
	}
	if sess.clusterID != c.Param("id") {
		return nil, errors.New("终端会话与集群不匹配")
	}
	sess.size.push(in.Cols, in.Rows)
	return true, nil
}

// detectContainerShell 为「自动」终端挑选容器内可用的交互 Shell：优先 bash（支持 Tab 补全），
// 其次 sh/ash/zsh。探测走一次短 exec；容器无可用 shell 时回退 /bin/sh，由后续会话报明确错误。
func detectContainerShell(ctx context.Context, v connection, ns, pod, container string) string {
	probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	const script = `if [ -x /bin/bash ]; then echo /bin/bash
elif [ -x /usr/bin/bash ]; then echo /usr/bin/bash
elif [ -x /bin/sh ]; then echo /bin/sh
elif [ -x /usr/bin/sh ]; then echo /usr/bin/sh
elif [ -x /bin/ash ]; then echo /bin/ash
elif [ -x /usr/bin/ash ]; then echo /usr/bin/ash
elif [ -x /bin/zsh ]; then echo /bin/zsh
elif [ -x /usr/bin/zsh ]; then echo /usr/bin/zsh
else exit 127; fi`
	out, err := v.runShell(probeCtx, ns, pod, container, script, nil, nil, 1024)
	if err != nil {
		return "/bin/sh"
	}
	lines := strings.Fields(string(out))
	if len(lines) > 0 {
		candidate := lines[len(lines)-1]
		if allowedShells[candidate] {
			return candidate
		}
	}
	return "/bin/sh"
}

var allowedShells = map[string]bool{
	"/bin/sh":       true,
	"/bin/bash":     true,
	"/bin/ash":      true,
	"/bin/zsh":      true,
	"/usr/bin/sh":   true,
	"/usr/bin/bash": true,
	"/usr/bin/ash":  true,
	"/usr/bin/zsh":  true,
}
