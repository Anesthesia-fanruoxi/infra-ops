// version.go 文档改动快照（本地知识库）。
//
// 目的：AI 改写是「整篇替换」，一旦手滑或改写跑偏，原来那版就没了。
// 所以在**每次改写前**把当前正文存一份到 data/knowledge/<session>/，
// 保存成功后整目录删除 —— 快照只服务于「这次会话里还没落盘的风险」，
// 不是长期版本库（长期版本交给 git/网盘，别在这里造第二套）。
//
// 为什么按 session 分目录而不是平铺：清理是「保存后删本次的临时文件」，
// 按会话一个目录才能一次删干净，也不会误删别的文档留下的快照。
package docs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/common/resp"
)

// knowledgeDir 快照根目录（相对应用工作目录 = 桌面版的 %APPDATA%\infra-ops）。
const knowledgeDir = "data/knowledge"

// sessionRe 会话 ID 白名单：只允许小写字母数字与短横线。
// 它会被拼进文件路径，任何 '.'、'\'、'/' 都可能变成路径穿越。
var sessionRe = regexp.MustCompile(`^[a-z0-9-]{8,64}$`)

// snapNameRe 快照文件名：<两位序号>-<时分秒>.<扩展名>
var snapNameRe = regexp.MustCompile(`^\d{2}-\d{6}\.[a-z0-9]{1,8}$`)

// SnapshotItem 一次快照。
type SnapshotItem struct {
	Seq    int    `json:"seq"`
	Name   string `json:"name"`   // 文件名（恢复时回传）
	Reason string `json:"reason"` // open / ai-rewrite / manual / before-restore
	At     string `json:"at"`
	Size   int    `json:"size"`
}

// snapshotMeta 会话元信息（与快照文件同目录，便于人工翻看）。
type snapshotMeta struct {
	Session    string         `json:"session"`
	DocName    string         `json:"doc_name"`
	SourcePath string         `json:"source_path"`
	OpenedAt   string         `json:"opened_at"`
	Items      []SnapshotItem `json:"items"`
}

type snapReq struct {
	Session string `json:"session"`
	Path    string `json:"path"`
	Content string `json:"content"`
	Reason  string `json:"reason"`
}

func sessionDir(session string) (string, error) {
	if !sessionRe.MatchString(session) {
		return "", fmt.Errorf("会话标识非法")
	}
	return filepath.Join(knowledgeDir, session), nil
}

func readMeta(dir, session string) snapshotMeta {
	m := snapshotMeta{Session: session}
	if b, err := os.ReadFile(filepath.Join(dir, "meta.json")); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func writeMeta(dir string, m snapshotMeta) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "meta.json"), b, 0o644)
}

// Snapshot POST /api/docs/snapshot —— 在改动前存一份当前正文。
func (h *Handler) Snapshot(c *gin.Context) {
	var req snapReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	dir, err := sessionDir(req.Session)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		resp.Fail(c, resp.CodeInternal, "创建快照目录失败："+err.Error())
		return
	}

	meta := readMeta(dir, req.Session)
	if meta.OpenedAt == "" {
		meta.OpenedAt = time.Now().Format("2006-01-02 15:04:05")
	}
	if req.Path != "" {
		meta.SourcePath = req.Path
		meta.DocName = filepath.Base(req.Path)
	}

	// 扩展名跟随原文（.md / .txt / .conf…），拿不到就用 .txt：快照是为了读，不挑格式
	ext := extOf(req.Path)
	if _, ok := textKinds[ext]; !ok {
		ext = ".txt"
	}
	seq := len(meta.Items) + 1
	now := time.Now()
	name := fmt.Sprintf("%02d-%s%s", seq, now.Format("150405"), ext)

	if err := os.WriteFile(filepath.Join(dir, name), []byte(req.Content), 0o644); err != nil {
		resp.Fail(c, resp.CodeInternal, "写入快照失败："+err.Error())
		return
	}
	meta.Items = append(meta.Items, SnapshotItem{
		Seq: seq, Name: name, Reason: req.Reason,
		At: now.Format("2006-01-02 15:04:05"), Size: len(req.Content),
	})
	if err := writeMeta(dir, meta); err != nil {
		resp.Fail(c, resp.CodeInternal, "写入快照索引失败："+err.Error())
		return
	}
	resp.OK(c, gin.H{"name": name, "seq": seq, "dir": dir, "count": len(meta.Items)})
}

// Snapshots GET /api/docs/snapshots?session= —— 列出本次会话的快照（按时间正序）。
func (h *Handler) Snapshots(c *gin.Context) {
	session := strings.TrimSpace(c.Query("session"))
	dir, err := sessionDir(session)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	meta := readMeta(dir, session)
	items := meta.Items
	sort.SliceStable(items, func(i, j int) bool { return items[i].Seq < items[j].Seq })
	resp.OK(c, gin.H{"items": items, "dir": dir, "doc_name": meta.DocName})
}

// SnapshotContent GET /api/docs/snapshot?session=&name= —— 读回指定快照（恢复用）。
func (h *Handler) SnapshotContent(c *gin.Context) {
	session := strings.TrimSpace(c.Query("session"))
	name := strings.TrimSpace(c.Query("name"))
	dir, err := sessionDir(session)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	if !snapNameRe.MatchString(name) {
		resp.Fail(c, resp.CodeBadRequest, "快照文件名非法")
		return
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		resp.Fail(c, resp.CodeNotFound, "快照不存在："+err.Error())
		return
	}
	resp.OK(c, gin.H{"content": string(b), "name": name, "size": len(b)})
}

// DropSnapshots DELETE /api/docs/snapshots?session= —— 保存成功后清理本次会话的全部快照。
func (h *Handler) DropSnapshots(c *gin.Context) {
	session := strings.TrimSpace(c.Query("session"))
	dir, err := sessionDir(session)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	// 只删自己建的目录：目标必须是 knowledgeDir 的直接子目录。
	// session 已过白名单，这里再挡一道 —— 删除类操作不该只依赖上一层校验。
	if filepath.Dir(filepath.Clean(dir)) != filepath.Clean(knowledgeDir) {
		resp.Fail(c, resp.CodeBadRequest, "拒绝删除该路径")
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		resp.Fail(c, resp.CodeInternal, "清理快照失败："+err.Error())
		return
	}
	resp.OK(c, gin.H{"removed": session})
}
