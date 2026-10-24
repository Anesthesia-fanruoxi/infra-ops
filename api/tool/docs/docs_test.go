package docs

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// buildZip 把若干「文件名 → 内容」写成一个 zip，返回路径。
// docx/xlsx 都是 zip，测试里手工造最小样本，不依赖任何 Office 组件。
func buildZip(t *testing.T, ext string, parts map[string]string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sample"+ext)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range parts {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return p
}

const docRels = `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="https://example.com/a" TargetMode="External"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="javascript:alert(1)" TargetMode="External"/>
</Relationships>`

// TestParseDocx 标题/加粗/表格/超链接/转义 一次验完。
func TestParseDocx(t *testing.T) {
	body := `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
 <w:body>
  <w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>部署说明</w:t></w:r></w:p>
  <w:p><w:r><w:rPr><w:b/></w:rPr><w:t>加粗</w:t></w:r><w:r><w:t>普通</w:t></w:r></w:p>
  <w:p><w:r><w:t>危险内容 &lt;script&gt;alert(1)&lt;/script&gt;</w:t></w:r></w:p>
  <w:p><w:hyperlink r:id="rId1"><w:r><w:t>官网</w:t></w:r></w:hyperlink></w:p>
  <w:p><w:hyperlink r:id="rId2"><w:r><w:t>坏链接</w:t></w:r></w:hyperlink></w:p>
  <w:p><w:pPr><w:numPr><w:ilvl w:val="0"/></w:numPr></w:pPr><w:r><w:t>列表项</w:t></w:r></w:p>
  <w:tbl>
   <w:tr><w:tc><w:tcPr><w:gridSpan w:val="2"/></w:tcPr><w:p><w:r><w:t>跨两列</w:t></w:r></w:p></w:tc></w:tr>
   <w:tr><w:tc><w:p><w:r><w:t>A</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>B</w:t></w:r></w:p></w:tc></w:tr>
  </w:tbl>
 </w:body>
</w:document>`
	p := buildZip(t, ".docx", map[string]string{
		"word/document.xml":            body,
		"word/_rels/document.xml.rels": docRels,
	})
	doc, err := Open(p)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	h := doc.HTML
	checks := map[string]string{
		"标题层级":  "<h1>部署说明</h1>",
		"加粗":    "<strong>加粗</strong>",
		"普通文本":  "普通",
		"脚本转义":  "&lt;script&gt;",
		"外链":    `href="https://example.com/a"`,
		"列表":    "<li>列表项</li>",
		"表格跨列":  `colspan="2"`,
		"表格单元格": "<td><p>A</p></td>",
	}
	for name, want := range checks {
		if !strings.Contains(h, want) {
			t.Fatalf("%s 未出现，期望包含 %q，实际：%s", name, want, h)
		}
	}
	if strings.Contains(h, "javascript:") {
		t.Fatal("javascript: 链接必须被丢弃")
	}
	if strings.Contains(h, "<script>") {
		t.Fatal("原文尖括号必须被转义")
	}
}

// TestParseXlsx 共享字符串 / 日期 / 稀疏补位 / 合并单元格。
func TestParseXlsx(t *testing.T) {
	wb := `<?xml version="1.0"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
 xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
 <sheets><sheet name="数据" sheetId="1" r:id="rId1"/></sheets>
</workbook>`
	wbRels := `<?xml version="1.0"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
 <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`
	sst := `<?xml version="1.0"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="2" uniqueCount="2">
 <si><t>名称</t></si>
 <si><r><t>备</t></r><r><t>注</t></r></si>
</sst>`
	styles := `<?xml version="1.0"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
 <cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="14"/></cellXfs>
</styleSheet>`
	sheet := `<?xml version="1.0"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
 <sheetData>
  <row r="1"><c r="A1" t="s"><v>0</v></c><c r="C1" t="s"><v>1</v></c></row>
  <row r="3"><c r="B3"><v>42</v></c><c r="D3" s="1"><v>45678</v></c></row>
  <row r="4"><c r="A4"><f>SUM(B3:B3)</f><v>42</v></c></row>
 </sheetData>
 <mergeCells count="1"><mergeCell ref="A1:B1"/></mergeCells>
</worksheet>`
	p := buildZip(t, ".xlsx", map[string]string{
		"xl/workbook.xml":            wb,
		"xl/_rels/workbook.xml.rels": wbRels,
		"xl/sharedStrings.xml":       sst,
		"xl/styles.xml":              styles,
		"xl/worksheets/sheet1.xml":   sheet,
	})

	sheets, warn, err := parseXlsx(p)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if warn != "" {
		t.Fatalf("小表不应有截断提示：%s", warn)
	}
	if len(sheets) != 1 || sheets[0].Name != "数据" {
		t.Fatalf("工作表 = %+v", sheets)
	}
	sh := sheets[0]
	if sh.Cols != 4 {
		t.Fatalf("列数 = %d，期望 4", sh.Cols)
	}
	if got := sh.Rows[0][0].V; got != "名称" {
		t.Fatalf("A1 = %q（共享字符串没解析出来）", got)
	}
	if got := sh.Rows[0][2].V; got != "备注" {
		t.Fatalf("C1 = %q（富文本共享字符串应拼接成「备注」）", got)
	}
	if got := sh.Rows[0][1].V; got != "" {
		t.Fatalf("B1 应为空（稀疏补位），实际 %q", got)
	}
	if got := sh.Rows[2][1].V; got != "42" {
		t.Fatalf("B3 = %q，期望 42（坐标补位）", got)
	}
	if got := sh.Rows[2][3].V; !strings.Contains(got, "-") || len(got) < 8 {
		t.Fatalf("D3 日期序列号未转换：%q", got)
	}
	if got := sh.Rows[3][0]; got.V != "42" || got.F != "SUM(B3:B3)" {
		t.Fatalf("A4 公式/值 = %+v", got)
	}
	if len(sh.Merges) != 1 || sh.Merges[0] != (Merge{R1: 0, C1: 0, R2: 0, C2: 1}) {
		t.Fatalf("合并区域 = %+v", sh.Merges)
	}
}

// TestCellPos 坐标解析：双字母列（AA/AB）与非单元格引用。
func TestCellPos(t *testing.T) {
	cases := []struct {
		ref string
		r   int
		c   int
		ok  bool
	}{
		{"A1", 0, 0, true},
		{"B3", 2, 1, true},
		{"AA10", 9, 26, true},
		{"AB1", 0, 27, true},
		{"1A", 0, 0, false},
		{"", 0, 0, false},
	}
	for _, c := range cases {
		r, col, ok := cellPos(c.ref)
		if r != c.r || col != c.c || ok != c.ok {
			t.Fatalf("cellPos(%q) = (%d,%d,%v)，期望 (%d,%d,%v)", c.ref, r, col, ok, c.r, c.c, c.ok)
		}
	}
}

// TestCoerceCell 另存时的类型推断：编号类必须保持文本。
func TestCoerceCell(t *testing.T) {
	if _, ok := coerceCell("42").(float64); !ok {
		t.Fatal("42 应转成数值")
	}
	if got, ok := coerceCell("001").(string); !ok || got != "001" {
		t.Fatalf("前导 0 必须保持文本，实际 %v", coerceCell("001"))
	}
	long := "1234567890123456789"
	if got, ok := coerceCell(long).(string); !ok || got != long {
		t.Fatalf("超长数字必须保持文本，实际 %v", coerceCell(long))
	}
	if got, ok := coerceCell("-3.5").(float64); !ok || got != -3.5 {
		t.Fatalf("负数解析失败：%v", coerceCell("-3.5"))
	}
	if got, ok := coerceCell("  ").(string); !ok || got != "" {
		t.Fatalf("空白应转空串，实际 %v", coerceCell("  "))
	}
}

// TestOpenText md / txt 走文本通道：md 标记为 markdown 交给前端渲染，其余按 plain。
func TestOpenText(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "a.md")
	if err := os.WriteFile(md, []byte("# 标题\n\n- 一\n- 二\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := Open(md)
	if err != nil {
		t.Fatalf("md 解析失败：%v", err)
	}
	if doc.Kind != "text" || doc.Format != "markdown" {
		t.Fatalf("md 应走 text/markdown，实际 %s/%s", doc.Kind, doc.Format)
	}
	if !strings.Contains(doc.Text, "# 标题") {
		t.Fatalf("md 正文没读到：%q", doc.Text)
	}

	txt := filepath.Join(dir, "b.log")
	os.WriteFile(txt, []byte("[ERROR] disk full\n"), 0o644)
	doc, err = Open(txt)
	if err != nil || doc.Format != "plain" {
		t.Fatalf("log 应为 plain：%+v %v", doc, err)
	}
}

// TestOpenTextGBK 中文 Windows 的 txt 常是 GBK，按 UTF-8 硬读会满屏乱码。
func TestOpenTextGBK(t *testing.T) {
	p := filepath.Join(t.TempDir(), "gbk.txt")
	raw, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("中文内容：部署失败"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := Open(p)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if doc.Text != "中文内容：部署失败" {
		t.Fatalf("GBK 未正确解码：%q", doc.Text)
	}
	if !strings.Contains(doc.Warning, "GB18030") {
		t.Fatalf("应提示编码转换，实际 %q", doc.Warning)
	}
	if doc.Encoding != "gb18030" {
		t.Fatalf("原编码 = %q，期望 gb18030", doc.Encoding)
	}
	// 覆盖保存要按原编码写回：编码后应与原字节完全一致，不能悄悄改成 UTF-8
	back, err := encodeText(doc.Text, doc.Encoding)
	if err != nil {
		t.Fatalf("按原编码回写失败：%v", err)
	}
	if string(back) != string(raw) {
		t.Fatalf("回写字节与原文不一致")
	}
}

// TestOpenUnsupported 不支持的格式给明确提示，而不是「打开空白」。
func TestOpenUnsupported(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.zip")
	if err := os.WriteFile(p, []byte("PK"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p); err == nil || !strings.Contains(err.Error(), "暂不支持") {
		t.Fatalf("期望「暂不支持」错误，实际 %v", err)
	}
}

// TestPlainTextForAI AI 分析喂给模型的是「纯文本」而不是 HTML：
// 这条如果回归，模型会看到一堆 <h1>/<td> 标签，结论质量直接塌。
func TestPlainTextForAI(t *testing.T) {
	body := `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
 <w:body>
  <w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>部署说明</w:t></w:r></w:p>
  <w:p><w:r><w:t>第一步：准备主机</w:t></w:r></w:p>
  <w:tbl><w:tr><w:tc><w:p><w:r><w:t>阶段</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>耗时</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
 </w:body>
</w:document>`
	docxPath := buildZip(t, ".docx", map[string]string{"word/document.xml": body})
	text, kind, err := plainText(docxPath)
	if err != nil {
		t.Fatalf("docx 提取失败：%v", err)
	}
	if !strings.Contains(text, "部署说明") || !strings.Contains(text, "第一步：准备主机") {
		t.Fatalf("docx 正文没提取到：%q", text)
	}
	if strings.Contains(text, "<h1>") || strings.Contains(text, "<w:") {
		t.Fatalf("给模型的内容不该带标签：%q", text)
	}
	if !strings.Contains(text, "| 阶段 | 耗时 |") {
		t.Fatalf("表格没转成文本行：%q", text)
	}
	if !strings.Contains(kind, "Word") {
		t.Fatalf("类型描述 = %q", kind)
	}

	// md 原样返回（前端渲染，AI 直接读 markdown 更好）
	md := filepath.Join(t.TempDir(), "a.md")
	os.WriteFile(md, []byte("# 标题\n\n正文"), 0o644)
	if got, k, err := plainText(md); err != nil || got != "# 标题\n\n正文" || !strings.Contains(k, "Markdown") {
		t.Fatalf("md = %q / %q / %v", got, k, err)
	}

	// pdf 明确不支持（标准库解析不了内容流）
	pdf := filepath.Join(t.TempDir(), "a.pdf")
	os.WriteFile(pdf, []byte("%PDF-1.4"), 0o644)
	if _, _, err := plainText(pdf); err == nil || !strings.Contains(err.Error(), "PDF") {
		t.Fatalf("pdf 应明确报不支持，实际 %v", err)
	}
}

// TestCurrentText 对话取文本的三条口径：
// 前端有内容就用前端的（用户可能刚改过）、没内容才读文件、非文本类明确拒绝改写。
func TestCurrentText(t *testing.T) {
	got, kind, err := currentText("C:/x/a.md", "前端改过的内容")
	if err != nil || got != "前端改过的内容" || kind != "markdown" {
		t.Fatalf("前端内容优先失败：%q / %q / %v", got, kind, err)
	}

	dir := t.TempDir()
	p := filepath.Join(dir, "a.md")
	if err := os.WriteFile(p, []byte("# 标题\n\n正文"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, kind, err = currentText(p, "")
	if err != nil || !strings.Contains(got, "# 标题") || kind != "markdown" {
		t.Fatalf("读文件失败：%q / %q / %v", got, kind, err)
	}

	docx := buildZip(t, ".docx", map[string]string{
		"word/document.xml": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>hi</w:t></w:r></w:p></w:body></w:document>`,
	})
	if _, _, err := currentText(docx, ""); err == nil || !strings.Contains(err.Error(), "只有文本类") {
		t.Fatalf("docx 应拒绝改写，实际 %v", err)
	}
}
