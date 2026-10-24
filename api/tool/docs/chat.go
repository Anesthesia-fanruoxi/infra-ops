// chat.go 文档对话（SSE）：同一个面板既回答问题，也能按指令改写文档。
//
// 两种输出的区分靠**围栏标记**而不是让模型自己声明：
//   - 普通回答 → Markdown 正文；
//   - 改写结果 → ```md-replace 围栏包裹的**完整新文档**。
//
// 为什么要求「完整全文」而不是 diff：diff 让模型生成时极易漏行、错位，
// 解析端还要做行号映射，错一次就把用户的文档改花；全文替换只要一个确认按钮，
// 失败模式简单（用户看一眼就知道对不对）。
package docs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	"infra-ops/common/aiconfig"
	"infra-ops/common/aiopenai"
	"infra-ops/common/resp"
)

const (
	// maxChatContent 送进对话的文档上限（字符）：改写要求模型回全文，
	// 输入输出各 2 万字已接近一次请求的合理预算。
	maxChatDocRunes = 20000
	// maxChatTurns 保留的历史轮数（user+assistant 各算一条，这里按条计）
	maxChatTurns = 12
	// replaceFence 改写输出的围栏标记
	replaceFence = "md-replace"
)

// docsChatSystem 对话系统的输出契约。
const docsChatSystem = `你是文档编辑助手。用户会给你一份当前文档和一条指令，你要判断这是「提问/分析」还是「修改文档」。

A. 提问/分析 → 直接用中文 Markdown 回答，可以引用原文片段，简洁准确。
B. 修改文档（改写、扩写、精简、翻译、调整结构、批量替换措辞等）→ 必须输出**修改后的完整文档全文**，
   并且整段放进 ` + "```" + replaceFence + ` 围栏里：
   - 必须是完整全文，不能只给片段、不能用「……（其余不变）」省略；
   - 不要输出 diff、不要输出行号；
   - 围栏之后用一两句话说明改了哪些地方。
   - 保持原文档的语言与 Markdown 结构（标题层级、列表、表格、代码块）。

规则：
1. 只依据文档内容与用户指令，不臆造事实；文档里没有的信息不要编。
2. 指令含糊到无法执行（例如只说「优化一下」却没给方向）时，先用一句话追问，不要擅自重写。
3. 不要输出与任务无关的客套话。`

const docsChatUser = `## 当前文档（%s，共 %d 字）
` + "```" + `%s
%s
` + "```" + `%s

## 指令
%s`

type chatMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatReq struct {
	Path string `json:"path"`
	// Content 前端当前的文档内容（用户可能已经手动改过）。
	// 优先用它而不是重新读文件，否则 AI 看到的是磁盘上的旧版本，改出来的东西会覆盖掉用户的编辑。
	Content  string    `json:"content"`
	Messages []chatMsg `json:"messages"`
	Prompt   string    `json:"prompt"`
}

// Chat POST /api/docs/chat —— 对当前文档进行对话或改写（SSE 流式）。
func (h *Handler) Chat(c *gin.Context) {
	var req chatReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		resp.Fail(c, resp.CodeBadRequest, "请输入要问的问题或修改要求")
		return
	}

	text, kind, err := currentText(req.Path, req.Content)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	if text == "" {
		resp.Fail(c, resp.CodeBadRequest, "这份文档没有可编辑的文本内容")
		return
	}
	truncated := ""
	if r := []rune(text); len(r) > maxChatDocRunes {
		text = string(r[:maxChatDocRunes])
		truncated = fmt.Sprintf("\n（文档过长，以上为前 %d 字）", maxChatDocRunes)
	}

	aiC, _, err := aiconfig.Client(h.d.Settings, h.d.CryptoS)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}

	lang := "markdown"
	if kind == "plain" {
		lang = "text"
	}
	msgs := []aiopenai.Message{{Role: "system", Content: docsChatSystem}}
	// 历史轮次原样带上（上下文连续性），但只保留最近若干条
	hist := req.Messages
	if len(hist) > maxChatTurns {
		hist = hist[len(hist)-maxChatTurns:]
	}
	for _, m := range hist {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		if strings.TrimSpace(m.Content) == "" {
			continue
		}
		msgs = append(msgs, aiopenai.Message{Role: m.Role, Content: m.Content})
	}
	msgs = append(msgs, aiopenai.Message{
		Role:    "user",
		Content: fmt.Sprintf(docsChatUser, filepath.Base(req.Path), len([]rune(text)), lang, text, truncated, prompt),
	})

	sw, ok := shared.NewSSEStream(c)
	if !ok {
		return
	}
	if _, err := aiC.ChatStream(c.Request.Context(), msgs, func(delta string) error {
		sw.Send("delta", gin.H{"text": delta})
		return nil
	}); err != nil {
		sw.Send("error", gin.H{"message": err.Error()})
		return
	}
	sw.Send("final", gin.H{"ok": true})
}

// currentText 取当前文档文本：优先用前端传的内容（可能已被编辑），否则读文件。
func currentText(path, content string) (string, string, error) {
	if s := strings.TrimSpace(content); s != "" {
		kind := "markdown"
		if ext := extOf(path); ext != ".md" && ext != ".markdown" && ext != ".mdx" {
			kind = "plain"
		}
		return content, kind, nil
	}
	if strings.TrimSpace(path) == "" {
		return "", "", fmt.Errorf("缺少文档内容")
	}
	ext := extOf(path)
	if _, ok := textKinds[ext]; !ok {
		return "", "", fmt.Errorf("只有文本类文档（md / txt / conf 等）支持对话改写；docx / xlsx / pdf 请用 AI 阅读分析")
	}
	doc, err := Open(path)
	if err != nil {
		return "", "", err
	}
	return doc.Text, doc.Format, nil
}

type saveTextReq struct {
	TargetPath string `json:"target_path"`
	Content    string `json:"content"`
	// Encoding 原文件编码：覆盖保存时按原样写回（前端从 /docs/open 的 doc.encoding 透传）
	Encoding string `json:"encoding"`
}

// SaveText POST /api/docs/save-text —— 把编辑后的文本写回原文件或另存为新文件。
// 只允许文本类扩展名：这条通道是给「编辑后落盘」用的，不能变成任意文件写入。
func (h *Handler) SaveText(c *gin.Context) {
	var req saveTextReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	target := strings.TrimSpace(req.TargetPath)
	if target == "" {
		resp.Fail(c, resp.CodeBadRequest, "缺少保存路径")
		return
	}
	if _, ok := textKinds[extOf(target)]; !ok {
		resp.Fail(c, resp.CodeBadRequest, "只能保存为文本类扩展名（md / txt / conf 等）")
		return
	}
	if req.Content == "" {
		resp.Fail(c, resp.CodeBadRequest, "内容为空，未保存")
		return
	}
	data, err := encodeText(req.Content, req.Encoding)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "按原编码转换失败："+err.Error())
		return
	}
	// 先写临时文件再改名：写到一半失败不会把用户已有的同名文件毁掉
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "写入失败："+err.Error())
		return
	}
	_ = os.Remove(target)
	if err := os.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		resp.Fail(c, resp.CodeInternal, "保存失败："+err.Error())
		return
	}
	resp.OK(c, gin.H{"path": target, "size": len(data)})
}
