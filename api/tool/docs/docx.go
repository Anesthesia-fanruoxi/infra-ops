// docx.go docx 只读渲染：word/document.xml → HTML 片段。
//
// 支持范围（够看，不追排版保真）：标题层级、段落对齐、粗/斜/下划线/删除线/颜色/字号、
// 有序无序列表、表格（含横向合并）、超链接、内联图片。
// 不做：分页、页眉页脚、脚注、域代码、浮动图片定位 —— 这些是「编辑/打印」才需要的东西。
package docs

import (
	"archive/zip"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"path"
	"strconv"
	"strings"
)

// relsDoc word/_rels/document.xml.rels（图片与超链接的 rId → 目标）。
type relsDoc struct {
	Relationships []struct {
		ID         string `xml:"Id,attr"`
		Target     string `xml:"Target,attr"`
		TargetMode string `xml:"TargetMode,attr"`
	} `xml:"Relationship"`
}

func parseDocx(p string) (string, string, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return "", "", fmt.Errorf("不是有效的 docx（zip 打不开）：%v", err)
	}
	defer zr.Close()

	var docXML, relsXML io.ReadCloser
	media := map[string][]byte{}
	for _, f := range zr.File {
		switch {
		case f.Name == "word/document.xml":
			docXML, err = f.Open()
			if err != nil {
				return "", "", fmt.Errorf("读取正文失败：%v", err)
			}
		case f.Name == "word/_rels/document.xml.rels":
			relsXML, err = f.Open()
			if err != nil {
				return "", "", fmt.Errorf("读取关系表失败：%v", err)
			}
		case strings.HasPrefix(f.Name, "word/media/"):
			// 图片先读进内存：docx 的图片总量通常几 MB，随用随读反而要重开 zip
			if fi := f.FileInfo(); fi.Size() <= maxImageBytes {
				rc, e := f.Open()
				if e != nil {
					continue
				}
				b, e := io.ReadAll(io.LimitReader(rc, maxImageBytes))
				rc.Close()
				if e == nil {
					media[f.Name] = b
				}
			}
		}
	}
	if docXML == nil {
		return "", "", fmt.Errorf("docx 里没有 word/document.xml（可能是旧版 .doc，请另存为 .docx）")
	}
	defer docXML.Close()

	rels := map[string]string{}
	if relsXML != nil {
		var rd relsDoc
		if err := xml.NewDecoder(relsXML).Decode(&rd); err == nil {
			for _, rel := range rd.Relationships {
				rels[rel.ID] = rel.Target
			}
		}
		relsXML.Close()
	}

	tree, err := parseXMLTree(docXML)
	if err != nil {
		return "", "", fmt.Errorf("解析正文失败：%v", err)
	}
	body := tree.child("body")
	if body == nil {
		return "", "", fmt.Errorf("docx 结构异常：找不到 body")
	}

	r := &docxRenderer{rels: rels, media: media}
	r.renderBody(body)
	if r.b.Len() > maxDocxHTML {
		return r.b.String()[:maxDocxHTML], "文档较长，预览已截断", nil
	}
	return r.b.String(), strings.Join(r.warn, "；"), nil
}

type docxRenderer struct {
	b        strings.Builder
	rels     map[string]string
	media    map[string][]byte
	imgCount int
	imgBytes int
	warn     []string
	listOpen bool
}

func (r *docxRenderer) renderBody(body *xnode) {
	for i := range body.Nodes {
		n := &body.Nodes[i]
		switch local(n.XMLName) {
		case "p":
			r.renderParagraph(n)
		case "tbl":
			r.closeList()
			r.renderTable(n)
		}
	}
	r.closeList()
}

func (r *docxRenderer) closeList() {
	if r.listOpen {
		r.b.WriteString("</ul>")
		r.listOpen = false
	}
}

func (r *docxRenderer) renderParagraph(p *xnode) {
	pPr := p.child("pPr")

	// 列表项：连续列表段落包一层 ul（编号样式不还原，序号由 CSS 给）
	if pPr.child("numPr") != nil {
		if !r.listOpen {
			r.b.WriteString(`<ul class="docx-ul">`)
			r.listOpen = true
		}
		r.b.WriteString("<li>")
		r.renderInline(p)
		r.b.WriteString("</li>")
		return
	}
	r.closeList()

	tag := "p"
	style := pPr.child("pStyle").val()
	if style == "Title" {
		tag = "h1"
	} else if strings.HasPrefix(style, "Heading") {
		if lv := strings.TrimPrefix(style, "Heading"); len(lv) == 1 && lv[0] >= '1' && lv[0] <= '6' {
			tag = "h" + lv
		}
	}

	// 空段落保留占位：Word 里空行就是间距，丢掉会让整篇挤在一起
	if strings.TrimSpace(p.allText()) == "" && p.findFirst("drawing") == nil && p.findFirst("br") == nil {
		r.b.WriteString(`<p class="docx-empty"></p>`)
		return
	}

	var attrs string
	switch pPr.child("jc").val() {
	case "center":
		attrs = ` class="docx-center"`
	case "right":
		attrs = ` class="docx-right"`
	}
	r.b.WriteString("<" + tag + attrs + ">")
	r.renderInline(p)
	r.b.WriteString("</" + tag + ">")
}

// renderInline 渲染段落里的行内内容（run / 超链接）。
func (r *docxRenderer) renderInline(n *xnode) {
	for i := range n.Nodes {
		c := &n.Nodes[i]
		switch local(c.XMLName) {
		case "r":
			r.renderRun(c)
		case "hyperlink":
			id := c.attr("id")
			target := r.rels[id]
			if isSafeLink(target) {
				r.b.WriteString(`<a href="` + html.EscapeString(target) + `" target="_blank" rel="noopener noreferrer">`)
				r.renderInline(c)
				r.b.WriteString("</a>")
			} else {
				// 内部书签/不可信协议：只渲染文字，不给链接
				r.renderInline(c)
			}
		case "ins": // 修订插入
			r.renderInline(c)
		}
	}
}

func (r *docxRenderer) renderRun(run *xnode) {
	rPr := run.child("rPr")
	var tags []string
	var styles []string

	if rPr != nil {
		if on(rPr.child("b")) {
			tags = append(tags, "strong")
		}
		if on(rPr.child("i")) {
			tags = append(tags, "em")
		}
		if u := rPr.child("u"); u != nil && u.val() != "none" {
			tags = append(tags, "u")
		}
		if on(rPr.child("strike")) {
			styles = append(styles, "text-decoration:line-through")
		}
		if c := rPr.child("color"); c != nil && c.val() != "auto" && isHexColor(c.val()) {
			styles = append(styles, "color:#"+c.val())
		}
		if sz := rPr.child("sz"); sz != nil {
			if half, err := strconv.Atoi(sz.val()); err == nil && half >= 8 && half <= 200 {
				styles = append(styles, fmt.Sprintf("font-size:%.1fpt", float64(half)/2))
			}
		}
		if hl := rPr.child("highlight"); hl != nil && hl.val() != "none" {
			styles = append(styles, "background:#FFF3A3")
		}
	}

	span := ""
	if len(styles) > 0 {
		span = `<span style="` + strings.Join(styles, ";") + `">`
	}
	for _, t := range tags {
		r.b.WriteString("<" + t + ">")
	}
	if span != "" {
		r.b.WriteString(span)
	}

	for i := range run.Nodes {
		c := &run.Nodes[i]
		switch local(c.XMLName) {
		case "t":
			r.b.WriteString(html.EscapeString(c.Text))
		case "br":
			r.b.WriteString("<br>")
		case "tab":
			r.b.WriteString(`<span class="docx-tab"></span>`)
		case "drawing", "pict":
			r.renderImage(c)
		}
	}

	if span != "" {
		r.b.WriteString("</span>")
	}
	for i := len(tags) - 1; i >= 0; i-- {
		r.b.WriteString("</" + tags[i] + ">")
	}
}

// renderImage 把内联图片转成 data URI（离线可看，不依赖原文件所在目录）。
func (r *docxRenderer) renderImage(n *xnode) {
	blip := n.findFirst("blip")
	if blip == nil {
		return
	}
	target := r.rels[blip.attr("embed")]
	key := "word/" + strings.TrimPrefix(target, "/")
	data, ok := r.media[key]
	if !ok {
		// 有些生成器写的是绝对路径或 ../media
		key = path.Clean("word/" + target)
		data, ok = r.media[key]
	}
	if !ok {
		return
	}
	if r.imgCount >= maxImages || r.imgBytes+len(data) > maxTotalImages {
		r.warn = append(r.warn, "图片过多，部分未内联")
		return
	}
	r.imgCount++
	r.imgBytes += len(data)
	mime := "image/png"
	switch strings.ToLower(path.Ext(key)) {
	case ".jpg", ".jpeg":
		mime = "image/jpeg"
	case ".gif":
		mime = "image/gif"
	case ".bmp":
		mime = "image/bmp"
	case ".svg":
		mime = "image/svg+xml"
	}
	r.b.WriteString(`<img class="docx-img" src="data:` + mime + ";base64," + base64.StdEncoding.EncodeToString(data) + `" alt="">`)
}

func (r *docxRenderer) renderTable(tbl *xnode) {
	r.b.WriteString(`<table class="docx-table"><tbody>`)
	for _, tr := range tbl.children("tr") {
		r.b.WriteString("<tr>")
		for _, tc := range tr.children("tc") {
			span := 1
			if gs := tc.child("tcPr").child("gridSpan"); gs != nil {
				if v, err := strconv.Atoi(gs.val()); err == nil && v > 1 && v <= 50 {
					span = v
				}
			}
			attrs := ""
			if span > 1 {
				attrs = fmt.Sprintf(` colspan="%d"`, span)
			}
			r.b.WriteString("<td" + attrs + ">")
			// 单元格里可能是多个段落
			for i := range tc.Nodes {
				c := &tc.Nodes[i]
				if local(c.XMLName) == "p" {
					r.renderParagraph(c)
				}
			}
			r.b.WriteString("</td>")
		}
		r.b.WriteString("</tr>")
	}
	r.b.WriteString("</tbody></table>")
}

// on 判断开关类属性（<w:b/> 或 <w:b w:val="1|true|on">），显式 0/false 视为关闭。
func on(n *xnode) bool {
	if n == nil {
		return false
	}
	switch strings.ToLower(n.val()) {
	case "0", "false", "off":
		return false
	}
	return true
}

func isHexColor(s string) bool {
	if len(s) != 6 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// isSafeLink 只放行 http/https：文档里的超链接是外部输入，别让 javascript:/file: 混进 DOM。
func isSafeLink(u string) bool {
	l := strings.ToLower(strings.TrimSpace(u))
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}
