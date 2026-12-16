package k8s

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"k8s.io/client-go/tools/remotecommand"

	"infra-ops/common/resp"
)

const (
	maxPreviewBytes = 256 << 10
	maxUploadBytes  = 8 << 20
	maxDownloadSize = 32 << 20
	maxListOutput   = 16 << 20
)

type fileEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Type  string `json:"type"` // d=目录 f=普通文件 l=符号链接
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
	Mode  string `json:"mode"`
}

type capBuffer struct {
	buf      bytes.Buffer
	max      int64
	exceeded bool
}

func (b *capBuffer) Write(p []byte) (int, error) {
	if b.exceeded {
		return len(p), nil
	}
	if int64(b.buf.Len()+len(p)) > b.max {
		b.exceeded = true
		return 0, errors.New("输出超过上限")
	}
	return b.buf.Write(p)
}

func scriptError(msg string) error {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return nil
	}
	if i := strings.Index(msg, "__IOERR__:"); i >= 0 {
		line := msg[i+len("__IOERR__:"):]
		if j := strings.IndexByte(line, '\n'); j >= 0 {
			line = line[:j]
		}
		return errors.New(strings.TrimSpace(line))
	}
	return nil
}

func validContainerTarget(ns, pod, container string) error {
	if !valid.MatchString(ns) || !valid.MatchString(pod) || !valid.MatchString(container) {
		return errors.New("命名空间、Pod 或容器名称无效")
	}
	return nil
}

func cleanContainerPath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "/", nil
	}
	if strings.ContainsRune(raw, 0) {
		return "", errors.New("路径无效")
	}
	if !strings.HasPrefix(raw, "/") {
		return "", errors.New("路径必须是绝对路径")
	}
	p := path.Clean(raw)
	if !strings.HasPrefix(p, "/") {
		return "", errors.New("路径无效")
	}
	return p, nil
}

// runExec 通过 K8s exec 在容器内执行命令（非 TTY），返回 stdout/stderr 与错误。
// 文件浏览统一依赖容器内的 /bin/sh；极简镜像（distroless）会返回明确错误。
func (v connection) runExec(ctx context.Context, ns, pod, container string, command []string, stdin []byte, maxOut int64) ([]byte, []byte, error) {
	rc, err := v.restConfig()
	if err != nil {
		return nil, nil, err
	}
	target, err := execURL(v.Server, ns, pod, container, command, false)
	if err != nil {
		return nil, nil, err
	}
	executor, err := remotecommand.NewSPDYExecutor(rc, "POST", target)
	if err != nil {
		return nil, nil, errors.New("无法创建容器执行器：" + err.Error())
	}
	if stdin == nil {
		stdin = []byte{}
	}
	out := &capBuffer{max: maxOut}
	errBuf := &capBuffer{max: 64 << 10}
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin:  bytes.NewReader(stdin),
		Stdout: out,
		Stderr: errBuf,
		Tty:    false,
	})
	if out.exceeded {
		return out.buf.Bytes(), errBuf.buf.Bytes(), errors.New("命令输出超过上限")
	}
	if err != nil {
		msg := strings.TrimSpace(errBuf.buf.String())
		if e := scriptError(msg); e != nil {
			return out.buf.Bytes(), errBuf.buf.Bytes(), e
		}
		if msg != "" {
			return out.buf.Bytes(), errBuf.buf.Bytes(), errors.New(msg)
		}
		return out.buf.Bytes(), errBuf.buf.Bytes(), friendlyExecError(err)
	}
	if e := scriptError(errBuf.buf.String()); e != nil {
		return out.buf.Bytes(), errBuf.buf.Bytes(), e
	}
	return out.buf.Bytes(), errBuf.buf.Bytes(), nil
}

func (v connection) runShell(ctx context.Context, ns, pod, container, script string, args []string, stdin []byte, maxOut int64) ([]byte, error) {
	command := append([]string{"/bin/sh", "-c", script, "sh"}, args...)
	out, _, err := v.runExec(ctx, ns, pod, container, command, stdin, maxOut)
	return out, err
}

func queryTarget(c *gin.Context) (string, string, string, error) {
	ns, pod, container := strings.TrimSpace(c.Query("ns")), strings.TrimSpace(c.Query("pod")), strings.TrimSpace(c.Query("container"))
	if err := validContainerTarget(ns, pod, container); err != nil {
		return "", "", "", err
	}
	return ns, pod, container, nil
}

const listScript = `target=$1
if [ ! -d "$target" ]; then echo "__IOERR__:目录不存在或无访问权限" >&2; exit 3; fi
cd "$target" 2>/dev/null || { echo "__IOERR__:无法进入目录" >&2; exit 3; }
for f in * .[!.]*; do
  if [ ! -e "$f" ] && [ ! -L "$f" ]; then continue; fi
  if [ -d "$f" ]; then t=d; elif [ -L "$f" ]; then t=l; else t=f; fi
  sz=0
  if [ "$t" != "d" ]; then sz=$(stat -c '%s' "./$f" 2>/dev/null || echo 0); fi
  mt=$(stat -c '%Y' "./$f" 2>/dev/null || echo 0)
  mo=$(stat -c '%a' "./$f" 2>/dev/null || echo '')
  printf '%s\0%s\0%s\0%s\0%s\0' "$t" "$sz" "$mt" "$mo" "$f"
done`

func parseFileList(data []byte, base string) []fileEntry {
	entries := make([]fileEntry, 0)
	parts := bytes.Split(data, []byte{0})
	for i := 0; i+4 < len(parts); i += 5 {
		name := string(parts[i+4])
		if name == "" {
			continue
		}
		t := string(parts[i])
		if t != "d" && t != "l" {
			t = "f"
		}
		size, _ := strconv.ParseInt(strings.TrimSpace(string(parts[i+1])), 10, 64)
		mtime, _ := strconv.ParseInt(strings.TrimSpace(string(parts[i+2])), 10, 64)
		mode := string(parts[i+3])
		entries = append(entries, fileEntry{
			Name:  name,
			Path:  path.Join(base, name),
			Type:  t,
			Size:  size,
			Mtime: mtime,
			Mode:  mode,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		di, dj := entries[i].Type == "d", entries[j].Type == "d"
		if di != dj {
			return di
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries
}

// looksBinary 判断预览片段是否为二进制。截断可能切在 UTF-8 多字节字符中间，
// 因此仅当去掉末尾 1~3 字节后仍不是合法 UTF-8 才判为二进制。
func looksBinary(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	if utf8.Valid(data) {
		return false
	}
	for trim := 1; trim <= 3 && trim < len(data); trim++ {
		if utf8.Valid(data[:len(data)-trim]) {
			return false
		}
	}
	return true
}

func (h handler) fileList(c *gin.Context, v connection) (any, error) {
	ns, pod, container, err := queryTarget(c)
	if err != nil {
		return nil, err
	}
	p, err := cleanContainerPath(c.Query("path"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	out, err := v.runShell(ctx, ns, pod, container, listScript, []string{p}, nil, maxListOutput)
	if err != nil {
		return nil, err
	}
	return gin.H{"path": p, "entries": parseFileList(out, p)}, nil
}

const readScript = `p=$1
if [ -d "$p" ]; then echo "__IOERR__:目标是目录，无法预览" >&2; exit 3; fi
if [ ! -f "$p" ]; then echo "__IOERR__:文件不存在或无访问权限" >&2; exit 4; fi
sz=$(wc -c < "$p" 2>/dev/null || echo 0)
printf '%s\0' "$sz"
head -c 262145 "$p"`

func (h handler) fileRead(c *gin.Context, v connection) (any, error) {
	ns, pod, container, err := queryTarget(c)
	if err != nil {
		return nil, err
	}
	p, err := cleanContainerPath(c.Query("path"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	out, err := v.runShell(ctx, ns, pod, container, readScript, []string{p}, nil, 1<<20)
	if err != nil {
		return nil, err
	}
	i := bytes.IndexByte(out, 0)
	if i < 0 {
		return nil, errors.New("读取文件结果格式异常")
	}
	size, _ := strconv.ParseInt(strings.TrimSpace(string(out[:i])), 10, 64)
	data := out[i+1:]
	truncated := len(data) > maxPreviewBytes
	if truncated {
		data = data[:maxPreviewBytes]
	}
	binary := looksBinary(data)
	content := ""
	if !binary {
		content = string(data)
	}
	return gin.H{"path": p, "size": size, "truncated": truncated, "binary": binary, "content": content}, nil
}

const writeScript = `p=$1
if [ -d "$p" ]; then echo "__IOERR__:目标是目录，无法写入" >&2; exit 3; fi
d=$(dirname "$p")
if [ ! -d "$d" ]; then echo "__IOERR__:目标目录不存在" >&2; exit 4; fi
cat > "$p" || { echo "__IOERR__:写入失败（权限不足或磁盘已满）" >&2; exit 5; }`

func (h handler) fileWrite(c *gin.Context) (any, error) {
	var in struct {
		NS        string `json:"ns"`
		Pod       string `json:"pod"`
		Container string `json:"container"`
		Path      string `json:"path"`
		Content   string `json:"content"` // base64
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		return nil, errors.New("请求参数无效")
	}
	ns, pod, container := strings.TrimSpace(in.NS), strings.TrimSpace(in.Pod), strings.TrimSpace(in.Container)
	if err := validContainerTarget(ns, pod, container); err != nil {
		return nil, err
	}
	p, err := cleanContainerPath(in.Path)
	if err != nil {
		return nil, err
	}
	if p == "/" {
		return nil, errors.New("不能写入根目录")
	}
	data, err := base64.StdEncoding.DecodeString(in.Content)
	if err != nil {
		return nil, errors.New("文件内容编码无效")
	}
	if len(data) > maxUploadBytes {
		return nil, errors.New("文件超过 8 MB，暂不支持通过页面直接上传")
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
	defer cancel()
	if _, err := v.runShell(ctx, ns, pod, container, writeScript, []string{p}, data, 1<<20); err != nil {
		return nil, err
	}
	return gin.H{"path": p, "size": len(data)}, nil
}

func (h handler) fileMkdir(c *gin.Context) (any, error) {
	var in struct {
		NS        string `json:"ns"`
		Pod       string `json:"pod"`
		Container string `json:"container"`
		Path      string `json:"path"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		return nil, errors.New("请求参数无效")
	}
	ns, pod, container := strings.TrimSpace(in.NS), strings.TrimSpace(in.Pod), strings.TrimSpace(in.Container)
	if err := validContainerTarget(ns, pod, container); err != nil {
		return nil, err
	}
	p, err := cleanContainerPath(in.Path)
	if err != nil {
		return nil, err
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	const script = `p=$1
if [ -e "$p" ] && [ ! -d "$p" ]; then echo "__IOERR__:同名文件已存在" >&2; exit 3; fi
mkdir -p "$p" || { echo "__IOERR__:创建目录失败（权限不足）" >&2; exit 4; }`
	if _, err := v.runShell(ctx, ns, pod, container, script, []string{p}, nil, 1<<20); err != nil {
		return nil, err
	}
	return gin.H{"path": p}, nil
}

func (h handler) fileRename(c *gin.Context) (any, error) {
	var in struct {
		NS        string `json:"ns"`
		Pod       string `json:"pod"`
		Container string `json:"container"`
		Path      string `json:"path"`
		Name      string `json:"name"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		return nil, errors.New("请求参数无效")
	}
	ns, pod, container := strings.TrimSpace(in.NS), strings.TrimSpace(in.Pod), strings.TrimSpace(in.Container)
	if err := validContainerTarget(ns, pod, container); err != nil {
		return nil, err
	}
	from, err := cleanContainerPath(in.Path)
	if err != nil {
		return nil, err
	}
	if from == "/" {
		return nil, errors.New("不能重命名根目录")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return nil, errors.New("新名称无效")
	}
	to := path.Join(path.Dir(from), name)
	if to == from {
		return gin.H{"path": to}, nil
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	const script = `if [ ! -e "$1" ] && [ ! -L "$1" ]; then echo "__IOERR__:源文件不存在" >&2; exit 3; fi
if [ -e "$2" ] || [ -L "$2" ]; then echo "__IOERR__:目标名称已存在" >&2; exit 4; fi
mv "$1" "$2" || { echo "__IOERR__:重命名失败" >&2; exit 5; }`
	if _, err := v.runShell(ctx, ns, pod, container, script, []string{from, to}, nil, 1<<20); err != nil {
		return nil, err
	}
	return gin.H{"path": to}, nil
}

func (h handler) fileDelete(c *gin.Context) (any, error) {
	var in struct {
		NS        string `json:"ns"`
		Pod       string `json:"pod"`
		Container string `json:"container"`
		Path      string `json:"path"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		return nil, errors.New("请求参数无效")
	}
	ns, pod, container := strings.TrimSpace(in.NS), strings.TrimSpace(in.Pod), strings.TrimSpace(in.Container)
	if err := validContainerTarget(ns, pod, container); err != nil {
		return nil, err
	}
	p, err := cleanContainerPath(in.Path)
	if err != nil {
		return nil, err
	}
	if p == "/" {
		return nil, errors.New("不能删除容器根目录")
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	const script = `rm -rf "$1" || { echo "__IOERR__:删除失败（权限不足或文件被占用）" >&2; exit 3; }`
	if _, err := v.runShell(ctx, ns, pod, container, script, []string{p}, nil, 1<<20); err != nil {
		return nil, err
	}
	return true, nil
}

func (h handler) fileDownload(c *gin.Context) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		resp.Fail(c, 400, err.Error())
		return
	}
	ns, pod, container, err := queryTarget(c)
	if err != nil {
		resp.Fail(c, 400, err.Error())
		return
	}
	p, err := cleanContainerPath(c.Query("path"))
	if err != nil {
		resp.Fail(c, 400, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	defer cancel()
	const script = `p=$1
if [ -d "$p" ]; then echo "__IOERR__:目标是目录，无法下载" >&2; exit 3; fi
if [ ! -f "$p" ]; then echo "__IOERR__:文件不存在或无访问权限" >&2; exit 4; fi
cat "$p"`
	data, err := v.runShell(ctx, ns, pod, container, script, []string{p}, nil, maxDownloadSize)
	if err != nil {
		resp.Fail(c, 400, err.Error())
		return
	}
	name := path.Base(p)
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
	c.Data(200, "application/octet-stream", data)
}
