// ai.go 文档 AI 阅读分析（SSE 流式）。
//
// 与主机安全的 AI 解读同一套口径：AI 只看**本地文本**，不接触任何远端资源；
// 配置缺失直接报错（普通 JSON 错误码，不进 SSE），不做静默降级。
//
// 输入统一先转成纯文本：docx 提段落与表格、xlsx 转制表符分隔、md/txt 原样。
// PDF 不做 —— 标准库解析不了内容流，硬凑出来的「文本」多半是乱码，不如明说。
package docs

import (
	"archive/zip"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	"infra-ops/common/aiconfig"
	"infra-ops/common/aiopenai"
	"infra-ops/common/resp"
)

const (
	// maxAITextBytes 送进模型的文本上限：60KB 约 2 万汉字，覆盖绝大多数文档；
	// 再长既挤爆上下文，也让结论变稀。
	maxAITextBytes = 60 << 10
	focusCap       = 300
)

// docsAISystem 文档分析的输出契约。
// 刻意要求「未提及就写未提及」：文档分析最怕模型把常识当文档内容补进去。
const docsAISystem = `你是文档阅读分析助手，帮运维快速读懂一份文档。规则：
1. 只依据给定文本作答，不臆造；文本里没有的信息写「文档未提及」。
2. 输出中文 Markdown，结构固定：
## 一句话结论
## 核心内容（分点，抓主线，不复述原文）
## 关键数据与结论（表格/指标/数字；没有就写「无」）
## 风险与疑点（矛盾、缺失、含糊之处；没有就写「未发现」）
## 待办与建议（可执行；命令放 ` + "```bash" + ` 围栏代码块）
3. 若文档是配置或脚本（.conf/.yaml/.sh/.ini 等），侧重说明：这段配置在做什么、有哪些风险项、改动前要注意什么。
4. 若用户给了「关注点」，在固定结构之后单独加一节「## 针对关注点」回答它。
5. 不复述原文大段内容，不输出与文档无关的内容。`

const docsAIUser = `文件名：%s
类型：%s
文本长度：%d 字%s

## 文档正文
%s
%s`

type aiReq struct {
	Path  string `json:"path"`
	Focus string `json:"focus"`
}

// AIStart POST /api/docs/ai —— 对当前文档做阅读分析（SSE 流式）。
func (h *Handler) AIStart(c *gin.Context) {
	var req aiReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	text, kind, err := plainText(req.Path)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		resp.Fail(c, resp.CodeBadRequest, "这份文档没有可分析的文本内容")
		return
	}
	note := ""
	if r := []rune(text); len(r) > maxAITextBytes/3 {
		// 按字符截断：中文 3 字节一个，60KB≈2 万字
		text = string(r[:maxAITextBytes/3])
		note = "（文本较长，以上为前 2 万字）"
	}

	aiC, _, err := aiconfig.Client(h.d.Settings, h.d.CryptoS)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}

	focus := strings.TrimSpace(req.Focus)
	if r := []rune(focus); len(r) > focusCap {
		focus = string(r[:focusCap])
	}
	focusBlock := ""
	if focus != "" {
		focusBlock = "\n## 用户关注点（优先回答）\n" + focus + "\n"
	}

	sw, ok := shared.NewSSEStream(c)
	if !ok {
		return
	}
	msgs := []aiopenai.Message{
		{Role: "system", Content: docsAISystem},
		{Role: "user", Content: fmt.Sprintf(docsAIUser,
			filepath.Base(req.Path), kind, len([]rune(text)), note, text, focusBlock)},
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

// plainText 把任意受支持的文档转成纯文本，并返回类型描述（给模型看的）。
func plainText(path string) (string, string, error) {
	if strings.TrimSpace(path) == "" {
		return "", "", fmt.Errorf("缺少文件路径")
	}
	ext := extOf(path)
	switch ext {
	case ".docx":
		s, err := docxPlain(path)
		return s, "Word 文档（已提取为纯文本，无排版信息）", err
	case ".xlsx", ".xlsm":
		s, err := xlsxPlain(path)
		return s, "Excel 表格（已转为制表符分隔文本，按工作表分段）", err
	case ".pdf":
		return "", "", fmt.Errorf("PDF 暂不支持 AI 分析：需要先提取文本（可另存为 txt 或 docx 后再分析）")
	}
	if _, ok := textKinds[ext]; ok {
		txt, _, _, err := readTextDoc(path)
		if ext == ".md" || ext == ".markdown" || ext == ".mdx" {
			return txt, "Markdown 文本", err
		}
		return txt, "纯文本（" + strings.TrimPrefix(ext, ".") + "）", err
	}
	return "", "", fmt.Errorf("暂不支持对 %s 做 AI 分析", ext)
}

// docxPlain 抽取 docx 的段落与表格文本（不保留样式）。
func docxPlain(path string) (string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", fmt.Errorf("不是有效的 docx：%v", err)
	}
	defer zr.Close()
	var rc io.ReadCloser
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			rc, err = f.Open()
			break
		}
	}
	if rc == nil {
		return "", fmt.Errorf("docx 里没有 word/document.xml（可能是旧版 .doc）")
	}
	defer rc.Close()
	tree, err := parseXMLTree(rc)
	if err != nil {
		return "", fmt.Errorf("解析正文失败：%v", err)
	}
	body := tree.child("body")
	if body == nil {
		return "", fmt.Errorf("docx 结构异常：找不到 body")
	}
	var b strings.Builder
	var walk func(*xnode)
	walk = func(n *xnode) {
		for i := range n.Nodes {
			c := &n.Nodes[i]
			switch local(c.XMLName) {
			case "p":
				if s := strings.TrimSpace(c.allText()); s != "" {
					b.WriteString(s)
					b.WriteByte('\n')
				}
			case "tbl":
				for _, tr := range c.children("tr") {
					var cells []string
					for _, tc := range tr.children("tc") {
						cells = append(cells, strings.TrimSpace(tc.allText()))
					}
					b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
				}
			default:
				walk(c)
			}
		}
	}
	walk(body)
	return b.String(), nil
}

// xlsxPlain 把表格转成制表符分隔文本（每张表最多 500 行，够模型抓结构）。
func xlsxPlain(path string) (string, error) {
	sheets, _, err := parseXlsx(path)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, sh := range sheets {
		b.WriteString("### 工作表：" + sh.Name + "\n")
		limit := len(sh.Rows)
		if limit > 500 {
			limit = 500
		}
		for _, row := range sh.Rows[:limit] {
			cells := make([]string, len(row))
			for i, c := range row {
				cells[i] = strings.ReplaceAll(c.V, "\t", " ")
			}
			line := strings.Join(cells, "\t")
			if strings.TrimSpace(line) != "" {
				b.WriteString(line + "\n")
			}
		}
		if len(sh.Rows) > 500 {
			b.WriteString(fmt.Sprintf("（本表共 %d 行，以上为前 500 行）\n", len(sh.Rows)))
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}
