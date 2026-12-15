// 部署远程执行运行时：前置依赖检查、单主机 SSH 执行、输出节流与缓冲。
package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	icrypto "infra-ops/common/crypto"
	"infra-ops/common/sshx"
	"infra-ops/model"
	"infra-ops/store/repo"
)

// TemplateRequires 解析模板前置依赖声明。
func TemplateRequires(t *model.DeployTemplate) []model.TemplateDependency {
	if t == nil || len(t.Requires) == 0 {
		return nil
	}
	var deps []model.TemplateDependency
	if err := json.Unmarshal(t.Requires, &deps); err != nil {
		return nil
	}
	return deps
}

// CheckRequires 对单主机执行前置依赖检查；全部通过返回空串，否则返回阻断提示。
//
// 必须区分两类失败，否则会把人带偏（真实踩过：主机密码失效，界面却提示「请先安装 Docker」）：
//   - 连不上主机 / 会话建不起来：这是执行环境问题，提示里带真实原因；
//   - 检查命令真的返回非 0：这才是依赖不满足，用模板声明的 hint。
//
// 多条检查共用一条 SSH 连接（原来是每条一拨，浪费且慢）。
func CheckRequires(hostRepo *repo.HostRepo, credRepo *repo.CredentialRepo, cryptoS *icrypto.Service,
	sshC *sshx.Client, hostID int64, reqs []model.TemplateDependency) string {
	checks := make([]model.TemplateDependency, 0, len(reqs))
	for _, d := range reqs {
		if strings.TrimSpace(d.Check) != "" {
			checks = append(checks, d)
		}
	}
	if len(checks) == 0 {
		return ""
	}

	client, host, err := DialHost(hostRepo, credRepo, cryptoS, sshC, hostID)
	if err != nil {
		return fmt.Sprintf("无法连接主机 %s，前置依赖检查未执行：%v", hostIPOf(host, hostID), err)
	}
	defer client.Close()

	for _, d := range checks {
		session, serr := client.NewSession()
		if serr != nil {
			return fmt.Sprintf("前置依赖检查执行失败（无法建立会话）：%v", serr)
		}
		out, rerr := session.CombinedOutput(d.Check)
		_ = session.Close()
		if rerr == nil {
			continue
		}
		return requireFailMessage(d, rerr, string(out))
	}
	return ""
}

// requireFailMessage 把一次检查失败翻译成给使用者看的文案。
// 只有「命令跑完了但退出码非 0」才算依赖不满足；连接中断之类的错误不得套用依赖提示。
func requireFailMessage(d model.TemplateDependency, err error, output string) string {
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) {
		if d.Hint != "" {
			return d.Hint
		}
		if out := strings.TrimSpace(output); out != "" {
			return "前置依赖不满足：" + firstLine(out)
		}
		return "前置依赖不满足：" + d.Check
	}
	return fmt.Sprintf("前置依赖检查执行失败：%v", err)
}

// hostIPOf 兜底取主机标识：DialHost 失败时 host 可能为空。
func hostIPOf(host *model.Host, hostID int64) string {
	if host != nil && host.IP != "" {
		return host.IP
	}
	return fmt.Sprintf("#%d", hostID)
}

// firstLine 取输出的第一行非空内容：检查命令的报错通常就一行，整段塞进提示会太吵。
func firstLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		if ln = strings.TrimSpace(ln); ln != "" {
			return ln
		}
	}
	return ""
}

// ExecHostWith 部署与编排共用的单主机执行：解密凭据→SSH 拨号→运行脚本。
func ExecHostWith(hostRepo *repo.HostRepo, credRepo *repo.CredentialRepo, cryptoS *icrypto.Service,
	sshC *sshx.Client, hostID int64, script string, onLog func(string)) (string, error) {
	client, _, err := DialHost(hostRepo, credRepo, cryptoS, sshC, hostID)
	if err != nil {
		return "", err
	}
	defer client.Close()

	return runRemoteScript(client, script, onLog)
}

// DialHost 部署族共用的单主机拨号：解密凭据 → SSH 连接。调用方负责关闭返回的 client。
func DialHost(hostRepo *repo.HostRepo, credRepo *repo.CredentialRepo, cryptoS *icrypto.Service,
	sshC *sshx.Client, hostID int64) (*ssh.Client, *model.Host, error) {
	host, err := hostRepo.GetByID(hostID)
	if err != nil || host == nil {
		return nil, nil, fmt.Errorf("主机不存在")
	}
	cred, err := credRepo.GetByID(host.CredentialID)
	if err != nil || cred == nil {
		return nil, nil, fmt.Errorf("凭据不存在")
	}
	secret, err := cryptoS.Decrypt(cred.EncryptedSecret)
	if err != nil {
		return nil, nil, fmt.Errorf("凭据解密失败: %w", err)
	}

	dialCfg := sshx.DialConfig{
		Addr:     fmt.Sprintf("%s:%d", host.IP, host.Port),
		Username: cred.Username,
	}
	if cred.Type == "private_key" {
		dialCfg.PrivateKey = secret
	} else {
		dialCfg.Password = string(secret)
	}
	client, err := sshC.Dial(dialCfg)
	if err != nil {
		return nil, nil, err
	}
	return client, host, nil
}

// runRemoteScript 在连接上执行脚本：合并输出落缓冲（上限 outputLimit，超出截断并留提示），
// 同时按 ~400ms 节流把增量输出回调给 onLog（SSE 实时日志），超时 600s。
func runRemoteScript(client *ssh.Client, script string, onLog func(string)) (string, error) {
	session, err := client.NewSession()
	if err != nil {
		return "", fmt.Errorf("new session: %w", err)
	}
	defer session.Close()

	tw := &streamTee{onLog: onLog}
	session.Stdout = tw
	session.Stderr = tw

	done := make(chan error, 1)
	go func() { done <- session.Run(script) }()

	flushTicker := time.NewTicker(400 * time.Millisecond)
	stop := make(chan struct{})
	defer func() { close(stop); flushTicker.Stop() }()
	go func() {
		for {
			select {
			case <-flushTicker.C:
				tw.Flush()
			case <-stop:
				return
			}
		}
	}()

	var execErr error
	select {
	case execErr = <-done:
		tw.Flush() // 收尾冲刷残余输出
	case <-time.After(execTimeout):
		_ = session.Close()
		tw.Flush()
		return tw.Snapshot(), fmt.Errorf("执行超时(%s)", execTimeout)
	}
	if execErr != nil {
		return tw.Snapshot(), fmt.Errorf("exit: %w", execErr)
	}
	return tw.Snapshot(), nil
}

// streamTee 把 SSH 输出同时写入全量快照与待发送增量区；Flush 由节流器周期调用。
type streamTee struct {
	mu      sync.Mutex
	all     limitedBuffer // 全量快照，最终落库
	pending []byte        // 待推送增量
	onLog   func(string)
}

func (w *streamTee) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.all.Write(p)
	// 没有订阅者：不攒增量，直接全量落快照。
	// 关键：绝不能往调用方（x/crypto 的 io.Copy）返回短写 —— 那会变成 ssh 层的
	// "short write" 错误把整次执行判失败（漏洞扫描这类无 onLog 的调用就踩过）。
	if w.onLog == nil {
		return len(p), nil
	}
	// 待发送区将溢出时先同步冲刷一次，保证输出顺序；本次数据再全额追加，
	// 不做截断（截断同样会构成短写）。
	if len(w.pending)+len(p) > 16<<10 && len(w.pending) > 0 {
		w.onLog(string(w.pending))
		w.pending = nil
	}
	w.pending = append(w.pending, p...)
	return len(p), nil
}

// Flush 把当前累积的增量输出推送给回调。
func (w *streamTee) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 || w.onLog == nil {
		return
	}
	w.onLog(string(w.pending))
	w.pending = nil
}

// Snapshot 返回全量输出快照。
func (w *streamTee) Snapshot() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.all.String()
}

// limitedBuffer 带写入上限的缓冲，防止超长输出撑爆内存；截断时在末尾留提示
// （静默截断会让「数据只剩一半」看起来像解析问题，排查代价大）。
type limitedBuffer struct {
	b         []byte
	truncated bool
}

func (w *limitedBuffer) Write(p []byte) (int, error) {
	if remain := outputLimit - len(w.b); remain > 0 {
		if len(p) > remain {
			p = p[:remain]
			w.truncated = true
		}
		w.b = append(w.b, p...)
	} else if len(p) > 0 {
		w.truncated = true
	}
	return len(p), nil
}

func (w *limitedBuffer) String() string {
	if w.truncated {
		return string(w.b) + "\n...(输出超出上限，已截断)"
	}
	return string(w.b)
}
