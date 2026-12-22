package host

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/ssh"

	"infra-ops/api/shared"
	"infra-ops/common/resp"
)

type terminalRegistry struct {
	sync.Mutex
	sessions map[string]*terminal
}

type terminal struct {
	hostID int64
	input  io.Writer
	resize func(int, int) error
	mu     sync.Mutex
}

type terminalSize struct {
	Cols int `json:"cols" binding:"required,min=1,max=1000"`
	Rows int `json:"rows" binding:"required,min=1,max=500"`
}

// SSH 的 stdout 和 stderr 会并发写入。JSON 将字节编码为 Base64，保留跨帧的 UTF-8。
type terminalOutput struct {
	mu sync.Mutex
	w  gin.ResponseWriter
}

func (out *terminalOutput) send(event string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	out.mu.Lock()
	defer out.mu.Unlock()
	_, err = fmt.Fprintf(out.w, "event: %s\ndata: %s\n\n", event, b)
	out.w.Flush()
	return err
}

func (out *terminalOutput) Write(p []byte) (int, error) {
	if err := out.send("output", p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Terminal 的生命周期由桌面 POST 流控制，关闭窗口时同时中断握手或运行中的 shell。
func (h *Handler) Terminal(c *gin.Context) {
	id := shared.ParseID(c)
	var size terminalSize
	if id <= 0 || c.ShouldBindJSON(&size) != nil {
		resp.Fail(c, resp.CodeBadRequest, "无效的主机或终端尺寸")
		return
	}
	host, err := h.hostRepo.GetByID(id)
	if err != nil || host == nil {
		resp.Fail(c, resp.CodeNotFound, "主机不存在")
		return
	}

	ctx := c.Request.Context()
	setup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client, code := h.dialHost(setup, host)
	if code != 0 {
		resp.Fail(c, code, connectionFailMsg(code))
		return
	}
	defer client.Close()
	stopSetup := context.AfterFunc(setup, func() { client.Close() })
	defer stopSetup()
	session, err := client.NewSession()
	if err != nil {
		resp.Fail(c, resp.CodeSSHConnFail, "无法创建 SSH 会话")
		return
	}
	stdin, err := session.StdinPipe()
	if err != nil || session.RequestPty("xterm-256color", size.Rows, size.Cols, ssh.TerminalModes{ssh.ECHO: 1}) != nil {
		resp.Fail(c, resp.CodeSSHConnFail, "服务器未能分配交互终端")
		return
	}
	out := &terminalOutput{w: c.Writer}
	session.Stdout, session.Stderr = out, out
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	if err = session.Shell(); err != nil {
		out.send("error", gin.H{"message": "服务器拒绝启动 Shell"})
		return
	}
	stopSetup()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	key := rand.Text()
	reg := &h.terminals
	reg.Lock()
	if reg.sessions == nil {
		reg.sessions = make(map[string]*terminal)
	}
	reg.sessions[key] = &terminal{hostID: id, input: stdin, resize: session.WindowChange}
	reg.Unlock()
	defer func() { reg.Lock(); delete(reg.sessions, key); reg.Unlock() }()
	if out.send("connected", gin.H{"session": key}) != nil {
		client.Close()
	}
	// Wait 同时等待输出复制完成，避免处理器返回后继续写响应。
	err = session.Wait()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		out.send("error", gin.H{"message": "SSH 会话异常结束"})
		return
	}
	out.send("final", gin.H{})
}

func (h *Handler) TerminalControl(c *gin.Context) {
	var req struct {
		Session string        `json:"session" binding:"required"`
		Data    string        `json:"data"`
		Size    *terminalSize `json:"size"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10)
	if c.ShouldBindJSON(&req) != nil || (req.Data == "") == (req.Size == nil) || len(req.Data) > 16384 {
		resp.Fail(c, resp.CodeBadRequest, "无效的终端输入")
		return
	}
	reg := &h.terminals
	reg.Lock()
	t := reg.sessions[req.Session]
	reg.Unlock()
	if t == nil || t.hostID != shared.ParseID(c) {
		resp.Fail(c, resp.CodeNotFound, "SSH 会话已结束")
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var err error
	if req.Size != nil {
		err = t.resize(req.Size.Rows, req.Size.Cols)
	} else {
		_, err = io.WriteString(t.input, req.Data)
	}
	if err != nil {
		resp.Fail(c, resp.CodeSSHConnFail, "终端通信失败")
		return
	}
	resp.OK(c, nil)
}
