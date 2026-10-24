// xlsx.go xlsx 读取：workbook/sheet/sharedStrings/styles → 矩形表格 + 合并区域。
//
// 三个必须处理的坑（不处理就是「看起来能打开，但数据是错的」）：
//   - 共享字符串：t="s" 的 <v> 是索引，不是值；
//   - 日期：单元格里存的是序列号（45678），要靠 styles.xml 的 numFmt 判断成日期，
//     否则用户看到的全是「45678」这类鬼数字；
//   - 稀疏：<row>/<c> 只记录有值的单元格，必须按 r="B3" 的坐标补齐，否则整表错列。
package docs

import (
	"archive/zip"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"
)

// ---------------- workbook 结构 ----------------

type workbookDoc struct {
	Sheets struct {
		Sheet []struct {
			Name string `xml:"name,attr"`
			RID  string `xml:"id,attr"` // r:id
		} `xml:"sheet"`
	} `xml:"sheets"`
}

type relsDocX struct {
	Relationships []struct {
		ID     string `xml:"Id,attr"`
		Target string `xml:"Target,attr"`
	} `xml:"Relationship"`
}

type sstDoc struct {
	SI []struct {
		T string `xml:"t"`
		R []struct {
			T string `xml:"t"`
		} `xml:"r"`
	} `xml:"si"`
}

type stylesDoc struct {
	NumFmts []struct {
		ID   int    `xml:"numFmtId,attr"`
		Code string `xml:"formatCode,attr"`
	} `xml:"numFmts>numFmt"`
	Xfs []struct {
		NumFmtID int `xml:"numFmtId,attr"`
	} `xml:"cellXfs>xf"`
}

type worksheetDoc struct {
	SheetData struct {
		Rows []struct {
			R     int     `xml:"r,attr"`
			Cells []xCell `xml:"c"`
		} `xml:"row"`
	} `xml:"sheetData"`
	MergeCells struct {
		Cells []struct {
			Ref string `xml:"ref,attr"`
		} `xml:"mergeCell"`
	} `xml:"mergeCells"`
}

// dateStyles 由 styles.xml 推出的「哪些样式是日期」布尔表。
type dateStyles []bool

func (d dateStyles) isDate(idx int) bool {
	return idx >= 0 && idx < len(d) && d[idx]
}

func parseXlsx(p string) ([]Sheet, string, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil, "", fmt.Errorf("不是有效的 xlsx（zip 打不开）：%v", err)
	}
	defer zr.Close()

	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	readAll := func(name string) ([]byte, bool) {
		f := files[name]
		if f == nil {
			return nil, false
		}
		rc, err := f.Open()
		if err != nil {
			return nil, false
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, 64<<20))
		if err != nil {
			return nil, false
		}
		return b, true
	}

	// 1) 工作表清单
	var wb workbookDoc
	if b, ok := readAll("xl/workbook.xml"); !ok || xml.Unmarshal(b, &wb) != nil {
		return nil, "", fmt.Errorf("xlsx 结构异常：读不到 xl/workbook.xml")
	}
	rels := map[string]string{}
	if b, ok := readAll("xl/_rels/workbook.xml.rels"); ok {
		var rd relsDocX
		if xml.Unmarshal(b, &rd) == nil {
			for _, r := range rd.Relationships {
				rels[r.ID] = r.Target
			}
		}
	}

	// 2) 共享字符串
	var shared []string
	if b, ok := readAll("xl/sharedStrings.xml"); ok {
		var sst sstDoc
		if xml.Unmarshal(b, &sst) == nil {
			shared = make([]string, len(sst.SI))
			for i, si := range sst.SI {
				if si.T != "" {
					shared[i] = si.T
					continue
				}
				var sb strings.Builder
				for _, r := range si.R {
					sb.WriteString(r.T)
				}
				shared[i] = sb.String()
			}
		}
	}

	// 3) 日期样式表
	dates := parseDateStyles(readAll)

	warn := ""
	out := make([]Sheet, 0, len(wb.Sheets.Sheet))
	for _, ws := range wb.Sheets.Sheet {
		target := rels[ws.RID]
		if target == "" {
			continue
		}
		name := path.Clean("xl/" + strings.TrimPrefix(target, "/"))
		b, ok := readAll(name)
		if !ok {
			continue
		}
		var w worksheetDoc
		if err := xml.Unmarshal(b, &w); err != nil {
			continue
		}
		sh, truncated := buildSheet(ws.Name, &w, shared, dates)
		if truncated && warn == "" {
			warn = fmt.Sprintf("表格较大，只预览前 %d 行 × %d 列", maxXLSXRows, maxXLSXCols)
		}
		out = append(out, sh)
	}
	if len(out) == 0 {
		return nil, "", fmt.Errorf("xlsx 里没有可读的工作表")
	}
	return out, warn, nil
}

// buildSheet 把稀疏行补成矩形；超出上限的部分丢弃并标记 truncated。
func buildSheet(name string, w *worksheetDoc, shared []string, dates dateStyles) (Sheet, bool) {
	sh := Sheet{Name: name}

	// 先扫一遍确定最大行列（只扫在上限内的部分）
	maxRow, maxCol := 0, 0
	truncated := false
	type pos struct{ r, c int }
	cells := map[pos]Cell{}
	for _, row := range w.SheetData.Rows {
		for _, c := range row.Cells {
			r, col, ok := cellPos(c.R)
			if !ok {
				continue
			}
			val, formula := cellValue(c, shared, dates)
			// 有坐标没值 = 只带格式的空单元格（真实 Excel 里整列设格式就会生成一堆）。
			// 它们既不算数据，也不能用来判定「被截断」——真实文件踩过：整列格式让每张表
			// 都误报「表格较大，只预览前 3000 行」。
			if val == "" && formula == "" {
				continue
			}
			if r >= maxXLSXRows || col >= maxXLSXCols {
				truncated = true
				continue
			}
			cells[pos{r, col}] = Cell{V: val, F: formula}
			if r+1 > maxRow {
				maxRow = r + 1
			}
			if col+1 > maxCol {
				maxCol = col + 1
			}
		}
	}
	sh.Cols = maxCol
	sh.Rows = make([][]Cell, maxRow)
	for i := range sh.Rows {
		sh.Rows[i] = make([]Cell, maxCol)
	}
	for p, v := range cells {
		sh.Rows[p.r][p.c] = v
	}

	for _, mc := range w.MergeCells.Cells {
		if m, ok := parseMerge(mc.Ref); ok {
			sh.Merges = append(sh.Merges, m)
		}
	}
	return sh, truncated
}

// xCell 单元格原始值。t 决定 <v> 怎么解释（s=共享字符串索引、b=布尔、e=错误…）。
type xCell struct {
	R  string `xml:"r,attr"`
	T  string `xml:"t,attr"`
	S  int    `xml:"s,attr"`
	V  string `xml:"v"`
	F  string `xml:"f"`
	IS struct {
		T string `xml:"t"`
	} `xml:"is"`
}

// cellValue 取单元格显示值与公式。
func cellValue(c xCell, shared []string, dates dateStyles) (string, string) {
	val := c.V
	switch c.T {
	case "s": // 共享字符串索引
		if i, err := strconv.Atoi(c.V); err == nil && i >= 0 && i < len(shared) {
			val = shared[i]
		} else {
			val = ""
		}
	case "inlineStr":
		val = c.IS.T
	case "b":
		if c.V == "1" {
			val = "TRUE"
		} else {
			val = "FALSE"
		}
	case "e": // 错误值（#DIV/0! 等）原样显示
	case "":
		// 数字：日期样式要转成年月日，否则用户看到的是 45678
		if dates.isDate(c.S) {
			if val = excelDate(c.V); val != "" {
				break
			}
		}
	}
	return clip(val, 500), c.F
}

// parseDateStyles 由 styles.xml 推出「样式索引 → 是否日期」。
func parseDateStyles(readAll func(string) ([]byte, bool)) dateStyles {
	b, ok := readAll("xl/styles.xml")
	if !ok {
		return nil
	}
	var sd stylesDoc
	if xml.Unmarshal(b, &sd) != nil {
		return nil
	}
	custom := map[int]bool{}
	for _, nf := range sd.NumFmts {
		custom[nf.ID] = isDateFormat(nf.Code)
	}
	out := make(dateStyles, len(sd.Xfs))
	for i, xf := range sd.Xfs {
		out[i] = isBuiltinDate(xf.NumFmtID) || custom[xf.NumFmtID]
	}
	return out
}

// isBuiltinDate Excel 内置的日期/时间格式 id（见 OOXML 规范 18.8.30 的常用子集）。
func isBuiltinDate(id int) bool {
	switch {
	case id >= 14 && id <= 22: // m/d/yyyy、d-mmm-yy、h:mm 等
		return true
	case id >= 27 && id <= 36: // 东亚日期格式
		return true
	case id >= 45 && id <= 47: // mm:ss、[h]:mm:ss
		return true
	case id >= 50 && id <= 58:
		return true
	}
	return false
}

// isDateFormat 自定义格式码里同时出现年/日才算日期（只出现 m 可能是月份也可能是分钟）。
func isDateFormat(code string) bool {
	l := strings.ToLower(code)
	if strings.Contains(l, "\\") { // 转义文本，避免把 "0.00\"年\"" 误判
		l = strings.ReplaceAll(l, "\\", "")
	}
	return (strings.Contains(l, "y") || strings.Contains(l, "d")) && !strings.Contains(l, "0.0")
}

// excelDate 序列号转日期。Excel 把 1900 当闰年（假的 2/29），故基准取 1899-12-30。
func excelDate(v string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || f <= 0 || f > 2958465 { // 9999-12-31 上限
		return ""
	}
	base := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	t := base.Add(time.Duration(f * 24 * float64(time.Hour)))
	if f < 1 { // 纯时间
		return t.Format("15:04:05")
	}
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 {
		return t.Format("2006-01-02")
	}
	return t.Format("2006-01-02 15:04")
}

// cellPos "B3" → (行 2, 列 1)，0-based。
func cellPos(ref string) (int, int, bool) {
	if ref == "" {
		return 0, 0, false
	}
	col, i := 0, 0
	for ; i < len(ref); i++ {
		ch := ref[i]
		if ch < 'A' || ch > 'Z' {
			break
		}
		col = col*26 + int(ch-'A'+1)
	}
	if i == 0 || i >= len(ref) {
		return 0, 0, false
	}
	row, err := strconv.Atoi(ref[i:])
	if err != nil || row < 1 {
		return 0, 0, false
	}
	return row - 1, col - 1, true
}

// parseMerge "A1:B2" → Merge（0-based 闭区间）。
func parseMerge(ref string) (Merge, bool) {
	parts := strings.Split(ref, ":")
	if len(parts) != 2 {
		return Merge{}, false
	}
	r1, c1, ok1 := cellPos(parts[0])
	r2, c2, ok2 := cellPos(parts[1])
	if !ok1 || !ok2 {
		return Merge{}, false
	}
	if r2 < r1 {
		r1, r2 = r2, r1
	}
	if c2 < c1 {
		c1, c2 = c2, c1
	}
	return Merge{R1: r1, C1: c1, R2: r2, C2: c2}, true
}
