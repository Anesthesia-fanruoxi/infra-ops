// draft.go 文档草稿（未保存改动的本地临时副本）。
//
// 与快照（version.go）的分工：
//   - 快照是「AI 改写前」的版本备份，按会话留在 data/knowledge/<session>/，可回退；
//   - 草稿是「这次编辑还没落盘」的当前内容，按文档标签存一份，重启/刷新后可恢复。
//
// 只有真正改过的文档才写草稿：打开、新建但没输入都不产生临时文件（用户明确要求）。
// 保存成功或关闭标签时删除对应草稿，不留长期副本。
package docs

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/common/resp"
)

const (
	// draftsDir 草稿根目录（相对应用工作目录）。
	draftsDir = "data/knowledge/drafts"
	// maxDraftBytes 单份草稿上限：文本本身限 2MB，xlsx 保存整表 JSON 会更大，
	// 留 8MB 余量；再大就不是「速览」场景了。
	maxDraftBytes = 8 << 20
)

// Draft 一份未保存文档的临时副本。
// Text 与 Sheets 按 Kind 二选一：text 存正文，xlsx 存整表（含用户改过的单元格）。
type Draft struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Path        string  `json:"path"`             // 原文件路径；新建文档为空
	Kind        string  `json:"kind"`             // text / xlsx
	Type        string  `json:"type,omitempty"`   // text 的文件类型（md/json/yaml…），决定高亮与预览
	Format      string  `json:"format,omitempty"` // text 的渲染方式：markdown / plain
	Encoding    string  `json:"encoding,omitempty"`
	Text        string  `json:"text,omitempty"`
	Sheets      []Sheet `json:"sheets,omitempty"`
	ActiveSheet int     `json:"active_sheet"`
	UpdatedAt   string  `json:"updated_at"`
}

// draftPath 草稿文件路径。ID 复用快照会话的白名单校验（小写字母数字与短横线），
// 它会被拼进文件名，任何 '.'、'\'、'/' 都可能变成路径穿越。
func draftPath(id string) (string, error) {
	if !sessionRe.MatchString(id) {
		return "", fmt.Errorf("草稿标识非法")
	}
	return filepath.Join(draftsDir, id+".json"), nil
}

// SaveDraft POST /api/docs/drafts —— 覆盖写一份草稿（改动后防抖调用）。
func (h *Handler) SaveDraft(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxDraftBytes)
	var req Draft
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "草稿写入失败（内容过大或格式错误）："+err.Error())
		return
	}
	if req.Kind != "text" && req.Kind != "xlsx" {
		resp.Fail(c, resp.CodeBadRequest, "不支持的草稿类型："+req.Kind)
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		req.Name = "未命名"
	}
	req.UpdatedAt = time.Now().Format("2006-01-02 15:04:05")

	path, err := draftPath(req.ID)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	if err := os.MkdirAll(draftsDir, 0o755); err != nil {
		resp.Fail(c, resp.CodeInternal, "创建草稿目录失败："+err.Error())
		return
	}
	b, err := json.Marshal(&req)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "序列化草稿失败："+err.Error())
		return
	}
	// 先写临时文件再改名：防抖周期内可能连续写入，半截文件不能顶替上一份完整草稿
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		resp.Fail(c, resp.CodeInternal, "写入草稿失败："+err.Error())
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		resp.Fail(c, resp.CodeInternal, "保存草稿失败："+err.Error())
		return
	}
	resp.OK(c, gin.H{"id": req.ID, "updated_at": req.UpdatedAt})
}

// ListDrafts GET /api/docs/drafts —— 列出全部草稿（按更新时间倒序），启动时恢复标签。
func (h *Handler) ListDrafts(c *gin.Context) {
	entries, err := os.ReadDir(draftsDir)
	if err != nil {
		if os.IsNotExist(err) {
			resp.OK(c, gin.H{"items": []Draft{}})
			return
		}
		resp.Fail(c, resp.CodeInternal, "读取草稿目录失败："+err.Error())
		return
	}
	items := make([]Draft, 0, len(entries))
	mods := make(map[string]time.Time, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !sessionRe.MatchString(id) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(draftsDir, name))
		if err != nil {
			continue
		}
		var d Draft
		if json.Unmarshal(b, &d) != nil {
			continue
		}
		d.ID = id // 文件名是唯一可信来源，防止内容里的 id 与文件对不上
		items = append(items, d)
		if fi, err := e.Info(); err == nil {
			mods[id] = fi.ModTime()
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].UpdatedAt != items[j].UpdatedAt {
			return items[i].UpdatedAt > items[j].UpdatedAt
		}
		// 同一秒内写入的多份草稿，用文件修改时间兜底，保证「最近的在前」
		return mods[items[i].ID].After(mods[items[j].ID])
	})
	resp.OK(c, gin.H{"items": items})
}

// DeleteDraft DELETE /api/docs/drafts?id= —— 保存成功或关闭标签后清理。
// 草稿不存在按成功处理：清理是幂等动作，不该因为已经删过就报错。
func (h *Handler) DeleteDraft(c *gin.Context) {
	id := strings.TrimSpace(c.Query("id"))
	path, err := draftPath(id)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		resp.Fail(c, resp.CodeInternal, "删除草稿失败："+err.Error())
		return
	}
	resp.OK(c, nil)
}
