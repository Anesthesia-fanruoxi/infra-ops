// docs.go 文档速览（docx / xlsx / pdf）。
//
// 定位（用户拍板）：**只读速览 + xlsx 值级另存**，不做 docx 编辑。
// docx 的「真编辑」依赖分页排版引擎，桌面小工具做不到；硬做只会产出「改完格式全乱」
// 的文件，比不能编辑更糟。xlsx 另存也一样：只保存数据，公式与样式明确不保留。
//
// 解析全部用标准库（archive/zip + encoding/xml），不引第三方文档 SDK ——
// OOXML 就是 zip + XML，只读预览不需要完整实现规范。
package docs

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

const (
	// maxFileBytes 单个文档上限：再大就不是「速览」了，解析耗时与内存都不划算
	maxFileBytes = 32 << 20
	// maxDocxHTML 生成的 HTML 上限（图片已内联，避免把整篇文档塞爆响应）
	maxDocxHTML = 8 << 20
	// 表格上限：超出只给前若干行列并标注截断，前端不做虚拟滚动
	maxXLSXRows = 3000
	maxXLSXCols = 120
	// 内联图片：单张 3MB、总量 10MB、最多 40 张（再多页面也没法看）
	maxImageBytes  = 3 << 20
	maxTotalImages = 10 << 20
	maxImages      = 40
	// maxTextBytes 纯文本上限：比 docx/xlsx 小得多 —— 文本是整段塞进 DOM，
	// 2MB 的日志已经足够让浏览器卡住，再大就该用专门的日志工具了。
	maxTextBytes = 2 << 20
)

// textKinds 纯文本类扩展名 → 渲染方式。
// html/xml 也按纯文本显示（转义后展示），绝不当 HTML 渲染 —— 打开别人的文件不能执行里面的脚本。
var textKinds = map[string]string{
	".md": "markdown", ".markdown": "markdown", ".mdx": "markdown",
	".txt": "plain", ".log": "plain", ".csv": "plain", ".tsv": "plain",
	".json": "plain", ".yaml": "plain", ".yml": "plain", ".toml": "plain",
	".ini": "plain", ".conf": "plain", ".cfg": "plain", ".env": "plain",
	".sh": "plain", ".bash": "plain", ".ps1": "plain", ".sql": "plain",
	".xml": "plain", ".html": "plain", ".htm": "plain", ".css": "plain",
	".py": "plain", ".go": "plain", ".js": "plain", ".ts": "plain",
	".java": "plain", ".service": "plain", ".properties": "plain",
}

// Document 一份已解析的文档。
type Document struct {
	Kind     string  `json:"kind"` // docx / xlsx / pdf / text
	Name     string  `json:"name"`
	Size     int64   `json:"size"`
	HTML     string  `json:"html,omitempty"`     // docx：转好的 HTML 片段
	Sheets   []Sheet `json:"sheets,omitempty"`   // xlsx
	Text     string  `json:"text,omitempty"`     // text：原始内容（md 由前端渲染）
	Format   string  `json:"format,omitempty"`   // text 的渲染方式：markdown / plain
	Encoding string  `json:"encoding,omitempty"` // text 的原编码：utf-8 / gb18030，覆盖保存时按原样写回
	Warning  string  `json:"warning,omitempty"`  // 截断/跳过图片/编码转换等说明
}

// Sheet 一张工作表（已按最大行列补齐成矩形，前端直接渲染）。
type Sheet struct {
	Name   string   `json:"name"`
	Rows   [][]Cell `json:"rows"`
	Cols   int      `json:"cols"`
	Merges []Merge  `json:"merges,omitempty"`
	// Truncated 为真表示原表超出上限，只给了前 maxXLSXRows × maxXLSXCols
	Truncated bool `json:"truncated,omitempty"`
}

// Cell 单元格：V 是显示值，F 是公式原文（有公式时展示为「=…」的提示）。
type Cell struct {
	V string `json:"v"`
	F string `json:"f,omitempty"`
}

// Merge 合并区域（0-based，闭区间）。前端据此做 rowspan/colspan。
type Merge struct {
	R1 int `json:"r1"`
	C1 int `json:"c1"`
	R2 int `json:"r2"`
	C2 int `json:"c2"`
}

// Open 按扩展名分发解析。
func Open(path string) (*Document, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("读取文件失败：%w", err)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("选中的是目录")
	}
	if fi.Size() > maxFileBytes {
		return nil, fmt.Errorf("文件过大（%.1f MB），速览上限 %d MB", float64(fi.Size())/(1<<20), maxFileBytes>>20)
	}
	ext := strings.ToLower(filepath.Ext(path))
	doc := &Document{Name: filepath.Base(path), Size: fi.Size()}

	switch ext {
	case ".docx":
		doc.Kind = "docx"
		html, warn, err := parseDocx(path)
		if err != nil {
			return nil, err
		}
		doc.HTML, doc.Warning = html, warn
	case ".xlsx", ".xlsm":
		doc.Kind = "xlsx"
		sheets, warn, err := parseXlsx(path)
		if err != nil {
			return nil, err
		}
		doc.Sheets, doc.Warning = sheets, warn
	case ".pdf":
		doc.Kind = "pdf" // 前端直接用内嵌查看器打开，不走解析
	default:
		format, ok := textKinds[ext]
		if !ok {
			return nil, fmt.Errorf("暂不支持 %s：可预览 docx / xlsx / pdf，以及 md / txt / log / csv / conf 等文本格式", ext)
		}
		doc.Kind, doc.Format = "text", format
		txt, warn, enc, err := readTextDoc(path)
		if err != nil {
			return nil, err
		}
		doc.Text, doc.Warning, doc.Encoding = txt, warn, enc
	}
	return doc, nil
}

// readTextDoc 读纯文本：截断 + 编码兜底，并返回原编码（覆盖保存时要按它写回）。
//
// GB18030 兜底是必须的：中文 Windows 的记事本/PowerShell 重定向产物大量是 GBK，
// 直接按 UTF-8 显示就是满屏乱码。判定方式很简单 —— 不是合法 UTF-8 就按 GB18030 解
// （它是 GBK 的超集，对中文文档的兼容面最大）。
func readTextDoc(path string) (string, string, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", "", fmt.Errorf("读取文件失败：%w", err)
	}
	warn := ""
	encoding := "utf-8"
	if len(raw) > maxTextBytes {
		raw = raw[:maxTextBytes]
		// 按字节截断可能切在 UTF-8 多字节中间，先修掉残字，否则前端显示一个「�」
		raw = bytes.ToValidUTF8(raw, nil)
		warn = "文本较大，只显示前 2MB（AI 分析同样只取前 2MB）"
	}
	if !utf8.Valid(raw) {
		if out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw); err == nil {
			raw = out
			encoding = "gb18030"
			warn = joinWarn(warn, "文件不是 UTF-8，已按 GB18030 解码显示")
		} else {
			raw = bytes.ToValidUTF8(raw, []byte("�"))
			warn = joinWarn(warn, "文件含无法识别编码的内容，部分字符可能显示异常")
		}
	}
	return string(raw), warn, encoding, nil
}

// encodeText 按原编码把编辑后的文本写回：GB18030 文件保存后仍是 GBK 系编码，
// 不会因为「预览时转成了 UTF-8」就在覆盖保存时悄悄改变原文件编码。
func encodeText(content, encoding string) ([]byte, error) {
	if strings.EqualFold(encoding, "gb18030") {
		return simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(content))
	}
	return []byte(content), nil
}

// joinWarn 拼接多条提示（警告可能有多个来源，不能互相覆盖）。
func joinWarn(a, b string) string {
	if a == "" {
		return b
	}
	return a + "；" + b
}

// extOf 返回小写扩展名（含点）。
func extOf(path string) string { return strings.ToLower(filepath.Ext(path)) }

// clip 按字符截断并加省略标记（表格单元格里偶尔有超长文本）。
func clip(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
