// 部署模板 CRUD：含变量声明校验与占位符一致性检查。
package deploy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/common/resp"
	"infra-ops/model"
	"infra-ops/store/repo"
)

var (
	varNameRe     = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	placeholderRe = regexp.MustCompile(`\{\{([a-zA-Z_][a-zA-Z0-9_]*)\}\}`)
	safeCheckRe   = regexp.MustCompile(`^[^\r\n\x00]+$`)
)

type deployTemplateHandler struct {
	tplRepo *repo.DeployRepo
}

func NewDeployTemplateHandler(tplRepo *repo.DeployRepo) *deployTemplateHandler {
	return &deployTemplateHandler{tplRepo: tplRepo}
}

type templateReq struct {
	Name        string          `json:"name" binding:"required"`
	Description string          `json:"description"`
	Category    string          `json:"category"`
	Target      string          `json:"target"` // host（默认）| k8s
	Script      string          `json:"script" binding:"required"`
	Variables   json.RawMessage `json:"variables"`
	Services    json.RawMessage `json:"services"`
	Requires    json.RawMessage `json:"requires"`
	Tags        json.RawMessage `json:"tags"`
	Assets      json.RawMessage `json:"assets"` // 离线资产声明（[{key,version,file_name,remote_dir,desc,fetch_urls}]）
}

// TplVar 模板变量声明。
type TplVar struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Default  string `json:"default"`
	Required bool   `json:"required"`
	// Type 变量输入形态："mysql"=平台 MySQL 连接选择器（值 = 连接 ID，空 = 手动填写）；
	// "bool"=开关；空 = 文本。渲染器不消费，仅前后端据此换控件。
	Type string `json:"type,omitempty"`
}

// List GET /api/deploy/templates
func (h *deployTemplateHandler) List(c *gin.Context) {
	items, err := h.tplRepo.ListTemplates()
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "查询模板失败: "+err.Error())
		return
	}
	if items == nil {
		items = []model.DeployTemplate{}
	}
	resp.OK(c, items)
}

// Create POST /api/deploy/templates
func (h *deployTemplateHandler) Create(c *gin.Context) {
	req, vars, ok := h.bindAndValidate(c)
	if !ok {
		return
	}
	t := &model.DeployTemplate{
		Name: req.Name, Description: req.Description, Category: req.Category,
		Target: normalizeTarget(req.Target),
		Script: req.Script, Variables: mustMarshal(vars),
		Services: req.Services, Requires: req.Requires, Tags: req.Tags, Assets: req.Assets,
	}
	id, err := h.tplRepo.CreateTemplate(t)
	if err != nil {
		resp.Fail(c, resp.CodeConflict, "创建失败：模板名可能已存在")
		return
	}
	resp.OK(c, gin.H{"id": id})
}

// Update PUT /api/deploy/templates/:id
func (h *deployTemplateHandler) Update(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	existing, err := h.tplRepo.GetTemplate(id)
	if err != nil || existing == nil {
		resp.Fail(c, resp.CodeNotFound, "模板不存在")
		return
	}
	if existing.IsBuiltin {
		resp.Fail(c, resp.CodeForbidden, "内置模板不可修改")
		return
	}
	req, vars, ok := h.bindAndValidate(c)
	if !ok {
		return
	}
	existing.Name = req.Name
	existing.Description = req.Description
	existing.Category = req.Category
	existing.Target = normalizeTarget(req.Target)
	existing.Script = req.Script
	existing.Variables = mustMarshal(vars)
	existing.Services = req.Services
	existing.Requires = req.Requires
	existing.Tags = req.Tags
	existing.Assets = req.Assets
	if err := h.tplRepo.UpdateTemplate(existing); err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "更新失败")
		return
	}
	resp.OK(c, nil)
}

// Delete DELETE /api/deploy/templates/:id
func (h *deployTemplateHandler) Delete(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	existing, err := h.tplRepo.GetTemplate(id)
	if err != nil || existing == nil {
		resp.Fail(c, resp.CodeNotFound, "模板不存在")
		return
	}
	if existing.IsBuiltin {
		resp.Fail(c, resp.CodeForbidden, "内置模板不可删除")
		return
	}
	if err := h.tplRepo.DeleteTemplate(id); err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "删除失败")
		return
	}
	resp.OK(c, nil)
}

// bindAndValidate 绑定请求并校验变量名合法性与占位符一致性。
func (h *deployTemplateHandler) bindAndValidate(c *gin.Context) (*templateReq, []TplVar, bool) {
	var req templateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误")
		return nil, nil, false
	}
	if req.Target != "" && req.Target != model.DeployTargetHost && req.Target != model.DeployTargetK8s {
		resp.Fail(c, resp.CodeBadRequest, "target 只能是 host 或 k8s")
		return nil, nil, false
	}
	vars, err := parseVariables(req.Variables)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return nil, nil, false
	}
	if err := validateRequires(req.Requires); err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return nil, nil, false
	}
	if err := validatePlaceholders(req.Script, vars); err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return nil, nil, false
	}
	return &req, vars, true
}

// validateRequires 校验前置依赖声明表：check 必填且为单行。
func validateRequires(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var deps []model.TemplateDependency
	if err := json.Unmarshal(raw, &deps); err != nil {
		return fmt.Errorf("requires 格式错误")
	}
	for i, d := range deps {
		if strings.TrimSpace(d.Check) == "" {
			return fmt.Errorf("第 %d 条依赖检查缺少 check 命令", i+1)
		}
		if !safeCheckRe.MatchString(d.Check) {
			return fmt.Errorf("第 %d 条依赖检查的 check 必须为单行命令", i+1)
		}
	}
	return nil
}

// parseVariables 解析并校验变量声明表。
func parseVariables(raw json.RawMessage) ([]TplVar, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var vars []TplVar
	if err := json.Unmarshal(raw, &vars); err != nil {
		return nil, fmt.Errorf("variables 格式错误")
	}
	seen := map[string]bool{}
	for _, v := range vars {
		if !varNameRe.MatchString(v.Name) {
			return nil, fmt.Errorf("非法变量名: %s", v.Name)
		}
		if seen[v.Name] {
			return nil, fmt.Errorf("重复变量名: %s", v.Name)
		}
		seen[v.Name] = true
	}
	return vars, nil
}

// validatePlaceholders 脚本中的 {{xxx}} 必须都在变量表中声明。
func validatePlaceholders(script string, vars []TplVar) error {
	declared := map[string]bool{}
	for _, v := range vars {
		declared[v.Name] = true
	}
	for _, m := range placeholderRe.FindAllStringSubmatch(script, -1) {
		name := m[1]
		// 内置变量(__name/__ip/__seq/__ip_last)由执行引擎在运行时注入，免声明
		if strings.HasPrefix(name, "__") {
			continue
		}
		if !declared[name] {
			return fmt.Errorf("脚本中的占位符 {{%s}} 未在变量表中声明", name)
		}
	}
	return nil
}

// RenderScript 用参数渲染脚本；缺失必填项报错。
func RenderScript(script string, rawVars json.RawMessage, params map[string]string) (string, error) {
	vars, err := parseVariables(rawVars)
	if err != nil {
		return "", err
	}
	out := script
	for _, v := range vars {
		val := v.Default
		if p, ok := params[v.Name]; ok && strings.TrimSpace(p) != "" {
			val = p
		}
		if v.Required && strings.TrimSpace(val) == "" {
			return "", fmt.Errorf("缺少必填参数: %s(%s)", v.Label, v.Name)
		}
		out = strings.ReplaceAll(out, "{{"+v.Name+"}}", val)
	}
	return out, nil
}

func mustMarshal(v interface{}) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// normalizeTarget 目标规范化：空值按主机部署处理（兼容全部存量模板与旧版前端请求）。
func normalizeTarget(s string) string {
	if strings.TrimSpace(s) == model.DeployTargetK8s {
		return model.DeployTargetK8s
	}
	return model.DeployTargetHost
}
