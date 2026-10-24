// api.go 文档速览的 HTTP 入口。
//
// 三个接口：open 解析文档、raw 原样返回文件（pdf 交给 WebView2 内置查看器，支持 Range）、
// save 把编辑后的表格另存为新的 xlsx。
//
// 文件路径来自前端（桌面端原生对话框选的），服务端只做存在性/大小/扩展名校验：
// 本应用是单机桌面形态、进程内直通、无监听端口，路径来源可信；
// 但仍不做「任意路径写」——save 只写 .xlsx 扩展名。
package docs

import (
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/common/crypto"
	"infra-ops/common/resp"
	"infra-ops/common/xlsx"
	"infra-ops/store/setting"
)

// Handler 文档速览处理器。
//
// Settings/CryptoS 只为 AI 分析用（读取模型配置、解密密钥）；预览与另存不碰它们。
type Handler struct {
	d Deps
}

// Deps 依赖注入（与其它工具页一致，避免在包内直接摸全局）。
type Deps struct {
	Settings *setting.SettingsRepo
	CryptoS  *crypto.Service
}

func NewHandler(d Deps) *Handler { return &Handler{d: d} }

type openReq struct {
	Path string `json:"path"`
}

// Open POST /api/docs/open —— 解析并返回文档内容。
func (h *Handler) Open(c *gin.Context) {
	var req openReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	p := strings.TrimSpace(req.Path)
	if p == "" {
		resp.Fail(c, resp.CodeBadRequest, "缺少文件路径")
		return
	}
	doc, err := Open(p)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	// 原始路径回给前端：另存、用系统程序打开都要用
	resp.OK(c, gin.H{"doc": doc, "path": p})
}

// Raw GET /api/docs/raw?path= —— 原样返回文件（pdf 预览用）。
// 必须支持 Range：PDF 查看器会分片请求，不支持的话大文件直接打不开。
func (h *Handler) Raw(c *gin.Context) {
	p := strings.TrimSpace(c.Query("path"))
	if p == "" {
		resp.Fail(c, resp.CodeBadRequest, "缺少文件路径")
		return
	}
	f, err := os.Open(p)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, "打开文件失败："+err.Error())
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		resp.Fail(c, resp.CodeBadRequest, "不是可读取的文件")
		return
	}
	if ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(p))); ct != "" {
		c.Header("Content-Type", ct)
	}
	c.Header("Content-Disposition", "inline")
	http.ServeContent(c.Writer, c.Request, fi.Name(), fi.ModTime(), f)
}

type saveReq struct {
	SourcePath string     `json:"source_path"` // 原文件，用于提示与默认命名
	TargetPath string     `json:"target_path"` // 前端用保存对话框拿到的目标路径
	SheetName  string     `json:"sheet_name"`
	Rows       [][]string `json:"rows"`
}

// Save POST /api/docs/save —— 把编辑后的表格另存为新 xlsx。
//
// 明确不保留：原样式、公式、多 sheet、图表、条件格式。另存是「数据导出」，
// 不是「保真编辑」——想保真只能用 WPS/Excel 打开原文件改。
func (h *Handler) Save(c *gin.Context) {
	var req saveReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	target := strings.TrimSpace(req.TargetPath)
	if target == "" {
		resp.Fail(c, resp.CodeBadRequest, "缺少保存路径")
		return
	}
	if !strings.EqualFold(filepath.Ext(target), ".xlsx") {
		resp.Fail(c, resp.CodeBadRequest, "只能保存为 .xlsx")
		return
	}
	if len(req.Rows) == 0 {
		resp.Fail(c, resp.CodeBadRequest, "没有可保存的数据")
		return
	}

	sheet := strings.TrimSpace(req.SheetName)
	if sheet == "" {
		sheet = "Sheet1"
	}
	// 第一行当表头：xlsx.Writer 的 header 会加粗并冻结首行，正好对应「表头」语义。
	// 若原表没有表头，第一行会在视觉上变成表头——这是「值级另存」的已知取舍。
	header := req.Rows[0]
	if len(header) == 0 {
		resp.Fail(c, resp.CodeBadRequest, "首行没有内容")
		return
	}

	// 先写临时文件再改名：中途失败不会留下半个 xlsx 覆盖用户的旧文件
	tmp := target + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, "创建文件失败："+err.Error())
		return
	}
	w, err := xlsx.NewWriter(f, sheet, header)
	if err != nil {
		f.Close()
		os.Remove(tmp)
		resp.Fail(c, resp.CodeInternal, "初始化 xlsx 失败："+err.Error())
		return
	}
	for _, row := range req.Rows[1:] {
		vals := make([]interface{}, len(row))
		for i, s := range row {
			vals[i] = coerceCell(s)
		}
		if err := w.WriteRow(vals); err != nil {
			f.Close()
			os.Remove(tmp)
			resp.Fail(c, resp.CodeInternal, "写入失败："+err.Error())
			return
		}
	}
	if err := w.Close(); err != nil {
		f.Close()
		os.Remove(tmp)
		resp.Fail(c, resp.CodeInternal, "收尾失败："+err.Error())
		return
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		resp.Fail(c, resp.CodeInternal, "关闭文件失败："+err.Error())
		return
	}
	_ = os.Remove(target)
	if err := os.Rename(tmp, target); err != nil {
		resp.Fail(c, resp.CodeInternal, "保存失败："+err.Error())
		return
	}
	resp.OK(c, gin.H{"path": target})
}

// coerceCell 纯数字转数值，其余保持字符串。
// 前导 0（编号、行政区划码）必须保持文本，否则 "001" 会变成 1；
// 超过 15 位（订单号/身份证）同样保持文本，float64 存不住那么多有效位。
func coerceCell(s string) interface{} {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	// 去掉符号后再判前导 0 与长度，但**转换仍用原串**（ParseFloat 自带符号，
	// 再手工取反会把 -3.5 变成 3.5 —— 已踩过一次）
	body := strings.TrimPrefix(t, "-")
	if body == "" || (len(body) > 1 && body[0] == '0') {
		return t
	}
	v, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return t
	}
	if strings.ContainsAny(t, "eE") || len(body) > 15 {
		return t
	}
	return v
}
