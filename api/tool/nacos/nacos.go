// Package nacos 工具-Nacos：连接配置 CRUD、命名空间与配置的查看 / 发布 / 删除。
//
// 鉴权口径：连接里配了账号密码就登录换 accessToken（Nacos 默认开启鉴权时必需），
// 没配则按匿名访问（多数内网实例没开鉴权）。密码只在建立客户端时解密，不下发前端。
package nacos

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	"infra-ops/common/crypto"
	"infra-ops/common/resp"
	"infra-ops/model"
	"infra-ops/store/repo"
)

// Handler Nacos 工具处理器。
type Handler struct {
	repo    *repo.NacosRepo
	cryptoS *crypto.Service
	audit   *repo.AuditRepo
}

func NewHandler(r *repo.NacosRepo, cs *crypto.Service, audit *repo.AuditRepo) *Handler {
	return &Handler{repo: r, cryptoS: cs, audit: audit}
}

type upsertReq struct {
	Name      string `json:"name" binding:"required"`
	Address   string `json:"address" binding:"required"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	Namespace string `json:"namespace"`
	Remark    string `json:"remark"`
}

// List GET /api/nacos
func (h *Handler) List(c *gin.Context) {
	page, pageSize := shared.ParsePage(c)
	items, total, err := h.repo.List(strings.TrimSpace(c.Query("keyword")), page, pageSize)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "查询 Nacos 连接失败")
		return
	}
	resp.OK(c, resp.PageData{List: items, Total: total, Page: page, PageSize: pageSize})
}

func (h *Handler) getByID(c *gin.Context) (*model.NacosConn, bool) {
	id := shared.ParseID(c)
	if id == 0 {
		resp.Fail(c, resp.CodeBadRequest, "无效的连接 ID")
		return nil, false
	}
	conn, err := h.repo.GetByID(id)
	if err != nil || conn == nil {
		resp.Fail(c, resp.CodeNotFound, "Nacos 连接不存在")
		return nil, false
	}
	return conn, true
}

// buildConn 归一化请求；密码为空时保留 nil（更新场景不覆盖原密码）。
func (h *Handler) buildConn(req *upsertReq) (*model.NacosConn, error) {
	address, err := normalizeBase(req.Address)
	if err != nil {
		return nil, err
	}
	conn := &model.NacosConn{
		Name:      strings.TrimSpace(req.Name),
		Address:   address,
		Username:  strings.TrimSpace(req.Username),
		Namespace: strings.TrimSpace(req.Namespace),
		Remark:    req.Remark,
	}
	if req.Password != "" {
		enc, err := h.cryptoS.Encrypt([]byte(req.Password))
		if err != nil {
			return nil, err
		}
		conn.EncryptedSecret = enc
	}
	return conn, nil
}

// Create POST /api/nacos
func (h *Handler) Create(c *gin.Context) {
	var req upsertReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	conn, err := h.buildConn(&req)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	id, err := h.repo.Create(conn)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate name") {
			resp.Fail(c, resp.CodeConflict, "连接名称已存在")
			return
		}
		resp.ErrHTTP(c, 500, resp.CodeInternal, "创建 Nacos 连接失败")
		return
	}
	resp.OK(c, gin.H{"id": id})
}

// Update PUT /api/nacos/:id
func (h *Handler) Update(c *gin.Context) {
	if _, ok := h.getByID(c); !ok {
		return
	}
	var req upsertReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	conn, err := h.buildConn(&req)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	if err := h.repo.Update(shared.ParseID(c), conn); err != nil {
		if strings.Contains(err.Error(), "duplicate name") {
			resp.Fail(c, resp.CodeConflict, "连接名称已存在")
			return
		}
		resp.ErrHTTP(c, 500, resp.CodeInternal, "更新 Nacos 连接失败")
		return
	}
	resp.OK(c, nil)
}

// Delete DELETE /api/nacos/:id
func (h *Handler) Delete(c *gin.Context) {
	id := shared.ParseID(c)
	if id == 0 {
		resp.Fail(c, resp.CodeBadRequest, "无效的连接 ID")
		return
	}
	if err := h.repo.Delete(id); err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "删除 Nacos 连接失败")
		return
	}
	resp.OK(c, nil)
}

// Detail GET /api/nacos/:id/detail —— 连接详情，**含明文密码**。
//
// 与 mysql/redis 那些工具的口径一致：单机桌面形态、无对外端口，密码与主密钥同处一份本地数据，
// 卡着不给看只会让「换个 Nacos 客户端登录」这种日常操作没处取密码。
// 取明文是敏感动作，手工补一条审计（审计中间件只覆盖写方法）。
func (h *Handler) Detail(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	var pw string
	if len(conn.EncryptedSecret) > 0 {
		plain, err := h.cryptoS.Decrypt(conn.EncryptedSecret)
		if err != nil {
			resp.ErrHTTP(c, 500, resp.CodeInternal, "解密密码失败：主密钥可能已更换，请重新填写密码")
			return
		}
		pw = string(plain)
	}
	h.auditReveal(conn)
	resp.OK(c, gin.H{
		"id": conn.ID, "name": conn.Name, "address": conn.Address,
		"username": conn.Username, "password": pw,
		"namespace": conn.Namespace, "remark": conn.Remark,
		"created_at": conn.CreatedAt, "updated_at": conn.UpdatedAt,
	})
}

// auditReveal 记录「看了哪条连接的明文密码」；消息里只放名称，不带密码本身。
func (h *Handler) auditReveal(conn *model.NacosConn) {
	if h.audit == nil {
		return
	}
	err := h.audit.Create(&model.AuditLog{
		Action:     "GET /nacos/:id/detail",
		TargetType: "nacos",
		TargetID:   conn.ID,
		HTTPStatus: 200,
		Code:       0,
		Message:    "查看 Nacos 连接详情：" + conn.Name,
	})
	if err != nil {
		log.Printf("audit nacos detail %d failed: %v", conn.ID, err)
	}
}

// open 解密密码并建立客户端。
func (h *Handler) open(conn *model.NacosConn) (*client, error) {
	var pw []byte
	if len(conn.EncryptedSecret) > 0 {
		dec, err := h.cryptoS.Decrypt(conn.EncryptedSecret)
		if err != nil {
			return nil, fmt.Errorf("解密连接密码失败")
		}
		pw = dec
	}
	return newClient(conn.Address, conn.Username, pw)
}

// Ping GET /api/nacos/:id/ping
//
// 用 /console/server/state 取版本与运行模式（老版本没有该接口时退回 readiness 探活）。
func (h *Handler) Ping(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	cl, err := h.open(conn)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout)
	defer cancel()

	started := time.Now()
	// state 用 map[string]interface{}：standalone_mode 在不同版本有字符串 / 布尔两种形态，
	// 强类型解析会因为一个字段把整份响应丢掉
	state := map[string]interface{}{}
	body, err := cl.do(ctx, http.MethodGet, "/nacos/v1/console/server/state", nil, nil)
	if err == nil {
		_ = json.Unmarshal(body, &state)
	} else {
		// 退回 readiness：只要实例活着就该返回 ok
		if _, rerr := cl.do(ctx, http.MethodGet, "/nacos/v1/console/health/readiness", nil, nil); rerr != nil {
			resp.Fail(c, resp.CodeInternal, "连接失败: "+rerr.Error())
			return
		}
	}
	version, _ := state["version"].(string)
	standalone := ""
	switch v := state["standalone_mode"].(type) {
	case string:
		standalone = v
	case bool:
		standalone = fmt.Sprint(v)
	}
	resp.OK(c, gin.H{
		"latency_ms": time.Since(started).Milliseconds(),
		"version":    version,
		"standalone": standalone,
	})
}

// Namespaces GET /api/nacos/:id/namespaces
//
// 兼容 2.x（{code,data:[...]}）与 1.x（{namespace:[...]}）两种响应形态。
func (h *Handler) Namespaces(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	cl, err := h.open(conn)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout)
	defer cancel()

	body, err := cl.do(ctx, http.MethodGet, "/nacos/v1/console/namespaces", nil, nil)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取命名空间失败: "+err.Error())
		return
	}
	list, err := parseNamespaces(body)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取命名空间失败: "+err.Error())
		return
	}
	resp.OK(c, gin.H{"list": list})
}

// parseNamespaces 解析 /console/namespaces 的两种响应形态（2.x 的 data、1.x 的 namespace）。
//
// 字段名必须按 Nacos 原样解析：展示名是 namespaceShowName（驼峰），
// 若按 namespace_show_name 解析会静默失败，前端就只能拿 UUID 当名字显示。
func parseNamespaces(body []byte) ([]model.NacosNamespace, error) {
	type nsItem struct {
		Namespace   string `json:"namespace"`
		ShowName    string `json:"namespaceShowName"`
		ShowNameAlt string `json:"namespace_show_name"` // 兼容个别代理 / 自研实现的蛇形命名
		Desc        string `json:"namespaceDesc"`
		ConfigCount int64  `json:"configCount"`
		Type        int    `json:"type"`
	}
	var raw struct {
		Code      int      `json:"code"`
		Data      []nsItem `json:"data"`
		Namespace []nsItem `json:"namespace"` // 1.x 老形态
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("Nacos 响应不是合法 JSON：%s", snippet(body))
	}
	items := raw.Data
	if len(items) == 0 {
		items = raw.Namespace
	}
	list := make([]model.NacosNamespace, 0, len(items))
	for _, it := range items {
		name := strings.TrimSpace(it.ShowName)
		if name == "" {
			name = strings.TrimSpace(it.ShowNameAlt)
		}
		// public 命名空间的 ID 是空串，前端需要一个可读的展示名
		if name == "" {
			name = "public"
		}
		list = append(list, model.NacosNamespace{
			ID:          it.Namespace,
			ShowName:    name,
			Desc:        it.Desc,
			ConfigCount: it.ConfigCount,
			Type:        it.Type,
		})
	}
	return list, nil
}

// namespaceOf 取本次请求的命名空间：显式传了 namespace_id 就按它（空串 = public），
// 没传才回落连接默认值。不能用「值为空即回落」——那样选 public 会被默认命名空间覆盖。
func namespaceOf(c *gin.Context, conn *model.NacosConn) string {
	if c.Request.URL.Query().Has("namespace_id") {
		return strings.TrimSpace(c.Query("namespace_id"))
	}
	return strings.TrimSpace(conn.Namespace)
}

// Configs GET /api/nacos/:id/configs?namespace_id=&data_id=&group=&page=&page_size=
//
// 用 Nacos 的模糊搜索（search=blur）；用户输入自动包 *，空输入用 * 表示不过滤。
func (h *Handler) Configs(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	cl, err := h.open(conn)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	page, pageSize := shared.ParsePage(c)

	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout)
	defer cancel()

	items, total, err := fetchConfigPage(ctx, cl, namespaceOf(c, conn), page, pageSize, fuzzy(c.Query("data_id")), fuzzy(c.Query("group")))
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取配置列表失败: "+err.Error())
		return
	}
	resp.OK(c, resp.PageData{List: items, Total: total, Page: page, PageSize: pageSize})
}

// fetchConfigPage 取一页配置（列表只有元信息，正文按需拉取）。
//
// ★ md5 兜底：Nacos 2.x 的检索接口 pageItems 里 md5 经常是 null（实测 2.3.2 全部为 null），
// 而合并命名空间的一致性判定完全靠 md5 —— 空 md5 会让所有条目被判成"一致"。
// 同一响应里 content 是完整正文，因此这里就地把 md5 算出来；只有连正文都没回
// （个别版本）才留空，由合并路径按需读详情补齐（见 fillMissingMD5）。
func fetchConfigPage(ctx context.Context, cl *client, ns string, page, pageSize int, dataID, group string) ([]model.NacosConfigItem, int64, error) {
	var raw struct {
		TotalCount int64 `json:"totalCount"`
		PageItems  []struct {
			// id 不解析：不同 Nacos 版本有数字 / 字符串两种形态，列表与详情定位用 dataId + group 即可
			DataID  string  `json:"dataId"`
			Group   string  `json:"group"`
			Tenant  string  `json:"tenant"`
			AppName string  `json:"appName"`
			Type    string  `json:"type"`
			MD5     string  `json:"md5"`
			Content *string `json:"content"` // 指针：区分"没带这个字段"和"正文就是空串"
		} `json:"pageItems"`
	}
	if err := cl.getJSON(ctx, "/nacos/v1/cs/configs", configQuery(ns, page, pageSize, dataID, group), &raw); err != nil {
		return nil, 0, err
	}
	items := make([]model.NacosConfigItem, 0, len(raw.PageItems))
	for _, it := range raw.PageItems {
		content := ""
		if it.Content != nil {
			content = *it.Content
		}
		md5 := it.MD5
		if md5 == "" && it.Content != nil {
			md5 = md5Hex(content)
		}
		items = append(items, model.NacosConfigItem{
			DataID: it.DataID, Group: it.Group, Tenant: it.Tenant,
			Type: it.Type, AppName: it.AppName, MD5: md5, Content: content,
		})
	}
	return items, raw.TotalCount, nil
}

// md5Hex 与 Nacos 的 md5 口径一致：正文 UTF-8 字节的 MD5 小写十六进制。
func md5Hex(content string) string {
	sum := md5.Sum([]byte(content))
	return hex.EncodeToString(sum[:])
}

// fuzzy 把用户输入收敛成 Nacos 模糊搜索表达式；空输入用 * 表示不过滤。
func fuzzy(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "*"
	}
	if strings.Contains(s, "*") {
		return s
	}
	return "*" + s + "*"
}

// configQuery 组装 v1 配置检索参数。
//
// 命名空间参数在 v1 里叫 tenant（namespaceId 是 v3 控制台 API 的叫法）：传 namespaceId
// 会被服务端静默忽略，永远落到 public，表现就是「命名空间选对了、配置列表却一条没有」。
func configQuery(ns string, page, pageSize int, dataID, group string) url.Values {
	return url.Values{
		"search":   {"blur"},
		"dataId":   {dataID},
		"group":    {group},
		"pageNo":   {fmt.Sprint(page)},
		"pageSize": {fmt.Sprint(pageSize)},
		"tenant":   {ns},
	}
}

// ConfigDetail GET /api/nacos/:id/config?namespace_id=&data_id=&group=
//
// show=all 取带类型与 md5 的 JSON；个别老版本只回纯文本，按正文兜底。
func (h *Handler) ConfigDetail(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	dataID := strings.TrimSpace(c.Query("data_id"))
	group := strings.TrimSpace(c.Query("group"))
	if dataID == "" || group == "" {
		resp.Fail(c, resp.CodeBadRequest, "缺少 data_id / group 参数")
		return
	}
	cl, err := h.open(conn)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout)
	defer cancel()

	// show=all 回的是 Nacos 自己的驼峰字段（dataId / appName），不是我们下发的下划线口径，
	// 直接解到 model.NacosConfigDetail 会认不出 dataId —— 于是整份响应被当成「正文」显示，
	// 界面上就是一坨转义过的 JSON。这里按原样先解，再投影到出参结构。
	detail, err := fetchConfigDetail(ctx, cl, namespaceOf(c, conn), dataID, group)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取配置失败: "+err.Error())
		return
	}
	resp.OK(c, detail)
}

// fetchConfigDetail 读单条配置正文（含类型 / md5）。
func fetchConfigDetail(ctx context.Context, cl *client, ns, dataID, group string) (model.NacosConfigDetail, error) {
	q := url.Values{
		"dataId": {dataID},
		"group":  {group},
		"tenant": {ns},
		"show":   {"all"},
	}
	body, err := cl.do(ctx, http.MethodGet, "/nacos/v1/cs/configs", q, nil)
	if err != nil {
		return model.NacosConfigDetail{}, err
	}
	return parseConfigDetail(body, dataID, group, ns), nil
}

// parseConfigDetail 解析单条配置：正常走 show=all 的 JSON，老版本不认该参数时按纯文本兜底。
func parseConfigDetail(body []byte, dataID, group, ns string) model.NacosConfigDetail {
	var raw struct {
		DataID  string `json:"dataId"`
		Group   string `json:"group"`
		Tenant  string `json:"tenant"`
		Type    string `json:"type"`
		AppName string `json:"appName"`
		MD5     string `json:"md5"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(body, &raw); err == nil && raw.DataID != "" {
		if raw.Tenant == "" {
			raw.Tenant = ns
		}
		return model.NacosConfigDetail{
			DataID: raw.DataID, Group: raw.Group, Tenant: raw.Tenant,
			Type: raw.Type, AppName: raw.AppName, MD5: raw.MD5, Content: raw.Content,
		}
	}
	return model.NacosConfigDetail{DataID: dataID, Group: group, Tenant: ns, Content: string(body)}
}

type publishReq struct {
	DataID      string  `json:"data_id" binding:"required"`
	Group       string  `json:"group" binding:"required"`
	NamespaceID *string `json:"namespace_id"` // nil = 用连接默认；空串 = public
	Content     string  `json:"content"`
	Type        string  `json:"type"`
	AppName     string  `json:"app_name"`
}

// PublishConfig POST /api/nacos/:id/config
//
// Nacos 发布接口成功返回 "true"，失败时 HTTP 仍是 200 但正文是错误描述——两种都要判。
func (h *Handler) PublishConfig(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	var req publishReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	ns := strings.TrimSpace(conn.Namespace)
	if req.NamespaceID != nil {
		ns = strings.TrimSpace(*req.NamespaceID)
	}
	typ := strings.TrimSpace(req.Type)
	if typ == "" {
		typ = "text"
	}
	cl, err := h.open(conn)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout)
	defer cancel()

	if err := publishConfig(ctx, cl, ns, strings.TrimSpace(req.DataID), strings.TrimSpace(req.Group), req.Content, typ, req.AppName); err != nil {
		resp.Fail(c, resp.CodeInternal, "发布失败: "+err.Error())
		return
	}
	resp.OK(c, gin.H{"published": true})
}

// publishConfig 发一版配置到指定命名空间。Nacos 成功回 "true"，失败时 HTTP 仍是 200
// 但正文是错误描述——两种都要判，不能只看 HTTP 状态。
func publishConfig(ctx context.Context, cl *client, ns, dataID, group, content, typ, appName string) error {
	if typ == "" {
		typ = "text"
	}
	form := url.Values{
		"dataId":  {dataID},
		"group":   {group},
		"content": {content},
		"tenant":  {ns},
		"type":    {typ},
	}
	if app := strings.TrimSpace(appName); app != "" {
		form.Set("appName", app)
	}
	body, err := cl.do(ctx, http.MethodPost, "/nacos/v1/cs/configs", nil, form)
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(string(body)), "true") {
		return fmt.Errorf("%s", snippet(body))
	}
	return nil
}
