// 合并命名空间：工具侧的虚拟命名空间（Nacos 里不存在这个 namespace）。
//
// 一条记录 = 若干真实命名空间 + 一份收录清单 + 显示编排。
//
// ★ 不变式（改这个文件前先读一遍）：除了「发布」以外的所有操作都不写 Nacos。
//   - 引入：只读成员配置做比对，通过后往本地 items 里加条目
//   - 隐藏 / 显示 / 排序 / 移出：只改本地 items
//   - 解散合并空间：只删本地这张记录，成员命名空间里的配置一份都不动
//   - 发布（MergedNSPublish，全文件唯一的 publishConfig 调用点）：写所有成员，且只针对已收录的条目
//     （合并空间不提供新建，未知 dataId 直接拒绝）
//
// 也就是说，用户在虚拟空间里做的整理动作全都是"本地视图"，唯一会碰到 Nacos 的是
// 编辑后发布。新增接口时请守住这条线，不要在这里引入第二个写配置的调用。
package nacos

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/api/shared"
	"infra-ops/common/resp"
	"infra-ops/model"
)

func (h *Handler) mergedByParam(c *gin.Context, connID int64) (*model.NacosMergedNamespace, bool) {
	id, _ := strconv.ParseInt(c.Param("mid"), 10, 64)
	if id <= 0 {
		resp.Fail(c, resp.CodeBadRequest, "无效的合并命名空间 ID")
		return nil, false
	}
	m, err := h.repo.GetMerged(id)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取合并命名空间失败")
		return nil, false
	}
	if m == nil || m.ConnID != connID {
		resp.Fail(c, resp.CodeBadRequest, "合并命名空间不存在")
		return nil, false
	}
	return m, true
}

// MergedNSList GET /api/nacos/:id/merged-ns
func (h *Handler) MergedNSList(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	list, err := h.repo.ListMerged(conn.ID)
	if err != nil {
		resp.Fail(c, resp.CodeInternal, "读取合并命名空间失败")
		return
	}
	resp.OK(c, gin.H{"list": list})
}

type mergedNSReq struct {
	Name       string                  `json:"name"`
	Namespaces []string                `json:"namespaces"`
	Items      []model.NacosMergedItem `json:"items"`
	Remark     string                  `json:"remark"`
}

func normalizeItems(items []model.NacosMergedItem) []model.NacosMergedItem {
	out := make([]model.NacosMergedItem, 0, len(items))
	seen := make(map[string]bool, len(items))
	for i, it := range items {
		it.DataID = strings.TrimSpace(it.DataID)
		it.Group = strings.TrimSpace(it.Group)
		if it.DataID == "" || it.Group == "" {
			continue
		}
		key := mergeKey(it.Group, it.DataID)
		if seen[key] {
			continue
		}
		seen[key] = true
		it.Sort = i
		out = append(out, it)
	}
	return out
}

// MergedNSCreate POST /api/nacos/:id/merged-ns
//
// 新建可以没有任何配置（items 为空），也可以带一批（界面在引入弹窗里先比对再提交）。
func (h *Handler) MergedNSCreate(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	var req mergedNSReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		resp.Fail(c, resp.CodeBadRequest, "请填写合并命名空间名称")
		return
	}
	nss := parseMergedNamespaces(req.Namespaces)
	if len(nss) < 2 {
		resp.Fail(c, resp.CodeBadRequest, "至少选择两个命名空间")
		return
	}
	m := &model.NacosMergedNamespace{
		ConnID: conn.ID, Name: name, Namespaces: nss,
		Items: normalizeItems(req.Items), Remark: strings.TrimSpace(req.Remark),
	}
	id, err := h.repo.CreateMerged(m)
	if err != nil {
		if shared.IsDuplicateErr(err) || strings.Contains(err.Error(), "UNIQUE") {
			resp.Fail(c, resp.CodeBadRequest, "同名合并命名空间已存在")
			return
		}
		resp.Fail(c, resp.CodeInternal, "新建失败")
		return
	}
	saved, _ := h.repo.GetMerged(id)
	if saved == nil {
		// 极少见：写成功但读不到，至少把 id 带回去，别让界面卡在"没选中"
		m.ID = id
		saved = m
	}
	resp.OK(c, saved)
}

// MergedNSUpdate PUT /api/nacos/:id/merged-ns/:mid
//
// 改名 / 改成员 / 显示编排都走这里。items 直接整体覆盖（编排就是重排 + 开关显示）。
func (h *Handler) MergedNSUpdate(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	m, ok := h.mergedByParam(c, conn.ID)
	if !ok {
		return
	}
	var req mergedNSReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	if name := strings.TrimSpace(req.Name); name != "" {
		m.Name = name
	}
	if len(req.Namespaces) > 0 {
		nss := parseMergedNamespaces(req.Namespaces)
		if len(nss) < 2 {
			resp.Fail(c, resp.CodeBadRequest, "至少选择两个命名空间")
			return
		}
		m.Namespaces = nss
	}
	if req.Items != nil {
		m.Items = normalizeItems(req.Items)
	}
	m.Remark = strings.TrimSpace(req.Remark)
	if err := h.repo.UpdateMerged(m); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			resp.Fail(c, resp.CodeBadRequest, "同名合并命名空间已存在")
			return
		}
		resp.Fail(c, resp.CodeInternal, "保存失败")
		return
	}
	saved, _ := h.repo.GetMerged(m.ID)
	resp.OK(c, saved)
}

// MergedNSRemove DELETE /api/nacos/:id/merged-ns/:mid
//
// 只删工具里的这份记录：Nacos 里的配置一份都不动。
func (h *Handler) MergedNSRemove(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	m, ok := h.mergedByParam(c, conn.ID)
	if !ok {
		return
	}
	if err := h.repo.DeleteMerged(m.ID); err != nil {
		resp.Fail(c, resp.CodeInternal, "删除失败")
		return
	}
	resp.OK(c, gin.H{"deleted": true})
}

// candidateItem 引入弹窗的一行：带状态与"是否已引入"。
type candidateItem struct {
	mergedItem
	Imported   bool `json:"imported"`
	Selectable bool `json:"selectable"` // 只有完全一致（same）的才允许引入
}

// MergedNSCandidates GET /api/nacos/:id/merged-ns/:mid/candidates?data_id=&group=
func (h *Handler) MergedNSCandidates(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	m, ok := h.mergedByParam(c, conn.ID)
	if !ok {
		return
	}
	cl, err := h.open(conn)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout*2)
	defer cancel()

	per := make(map[string][]model.NacosConfigItem, len(m.Namespaces))
	for _, ns := range m.Namespaces {
		items, err := listAllConfigs(ctx, cl, ns, fuzzy(c.Query("data_id")), fuzzy(c.Query("group")))
		if err != nil {
			resp.Fail(c, resp.CodeInternal, "读取命名空间「"+nsLabel(ns)+"」的配置失败: "+err.Error())
			return
		}
		per[ns] = items
	}
	fillMissingMD5(ctx, cl, m.Namespaces, per)
	imported := make(map[string]bool, len(m.Items))
	for _, it := range m.Items {
		imported[mergeKey(it.Group, it.DataID)] = true
	}
	union := mergeConfigItems(m.Namespaces, per)
	list := make([]candidateItem, 0, len(union))
	for _, it := range union {
		list = append(list, candidateItem{
			mergedItem: it,
			Imported:   imported[mergeKey(it.Group, it.DataID)],
			Selectable: it.State == "same",
		})
	}
	resp.OK(c, gin.H{"list": list, "namespaces": m.Namespaces})
}

type importReq struct {
	Items []struct {
		DataID string `json:"data_id"`
		Group  string `json:"group"`
	} `json:"items"`
}

// MergedNSImport POST /api/nacos/:id/merged-ns/:mid/items
//
// 引入前逐个复核一致性：只要有一条在成员之间不一致或缺失，整批拒绝。
// 校验必须在服务端做——界面上的勾选状态只能说明"点的时候是一致的"。
func (h *Handler) MergedNSImport(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	m, ok := h.mergedByParam(c, conn.ID)
	if !ok {
		return
	}
	var req importReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	if len(req.Items) == 0 {
		resp.Fail(c, resp.CodeBadRequest, "没有选择要引入的配置")
		return
	}
	cl, err := h.open(conn)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout*2)
	defer cancel()

	per := make(map[string][]model.NacosConfigItem, len(m.Namespaces))
	for _, ns := range m.Namespaces {
		items, err := listAllConfigs(ctx, cl, ns, "*", "*")
		if err != nil {
			resp.Fail(c, resp.CodeInternal, "读取命名空间「"+nsLabel(ns)+"」的配置失败: "+err.Error())
			return
		}
		per[ns] = items
	}
	fillMissingMD5(ctx, cl, m.Namespaces, per)
	union := mergeConfigItems(m.Namespaces, per)
	byKey := make(map[string]mergedItem, len(union))
	for _, it := range union {
		byKey[mergeKey(it.Group, it.DataID)] = it
	}

	have := make(map[string]bool, len(m.Items))
	for _, it := range m.Items {
		have[mergeKey(it.Group, it.DataID)] = true
	}
	bad := make([]string, 0)
	added := 0
	for _, want := range req.Items {
		key := mergeKey(strings.TrimSpace(want.Group), strings.TrimSpace(want.DataID))
		if have[key] {
			continue
		}
		it, ok := byKey[key]
		if !ok {
			bad = append(bad, want.DataID+"（成员命名空间里都不存在）")
			continue
		}
		if it.State != "same" {
			bad = append(bad, want.DataID+"（"+stateText(it.State)+"）")
			continue
		}
		m.Items = append(m.Items, model.NacosMergedItem{
			DataID: it.DataID, Group: it.Group, Type: it.Type, Visible: true, Sort: len(m.Items),
		})
		have[key] = true
		added++
	}
	if len(bad) > 0 {
		resp.Fail(c, resp.CodeBadRequest, "以下配置在成员命名空间之间不一致，无法引入："+strings.Join(bad, "；"))
		return
	}
	// 重新编号，保证新引入的排在做过的编排之后且不留空洞
	m.Items = normalizeItems(m.Items)
	if err := h.repo.UpdateMerged(m); err != nil {
		resp.Fail(c, resp.CodeInternal, "引入失败")
		return
	}
	saved, _ := h.repo.GetMerged(m.ID)
	resp.OK(c, gin.H{"added": added, "merged": saved})
}

func stateText(s string) string {
	switch s {
	case "diff":
		return "内容不一致"
	case "partial":
		return "只存在一份"
	case "missing":
		return "成员里都不存在"
	case "unknown":
		return "无法判定（读不到内容）"
	default:
		return "一致"
	}
}

// mergedRows 把收录清单与实时并集对齐：清单里有、Nacos 里全没了的，也照样列出来标 missing。
func mergedRows(m *model.NacosMergedNamespace, union []mergedItem, onlyVisible bool) []mergedItem {
	byKey := make(map[string]mergedItem, len(union))
	for _, it := range union {
		byKey[mergeKey(it.Group, it.DataID)] = it
	}
	rows := make([]mergedItem, 0, len(m.Items))
	for _, stored := range m.Items {
		if onlyVisible && !stored.Visible {
			continue
		}
		key := mergeKey(stored.Group, stored.DataID)
		if it, ok := byKey[key]; ok {
			it.Sort = stored.Sort
			rows = append(rows, it)
			continue
		}
		sides := make([]mergedSource, len(m.Namespaces))
		for i, ns := range m.Namespaces {
			sides[i] = mergedSource{Namespace: ns}
		}
		rows = append(rows, mergedItem{
			DataID: stored.DataID, Group: stored.Group, Type: stored.Type,
			State: "missing", Sources: sides,
		})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Sort < rows[j].Sort })
	return rows
}

// MergedNSConfigs GET /api/nacos/:id/merged-ns/:mid/configs?data_id=&group=&page=&page_size=
func (h *Handler) MergedNSConfigs(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	m, ok := h.mergedByParam(c, conn.ID)
	if !ok {
		return
	}
	cl, err := h.open(conn)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	page, pageSize := shared.ParsePage(c)
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout*2)
	defer cancel()

	per := make(map[string][]model.NacosConfigItem, len(m.Namespaces))
	for _, ns := range m.Namespaces {
		items, err := listAllConfigs(ctx, cl, ns, fuzzy(c.Query("data_id")), fuzzy(c.Query("group")))
		if err != nil {
			resp.Fail(c, resp.CodeInternal, "读取命名空间「"+nsLabel(ns)+"」的配置失败: "+err.Error())
			return
		}
		per[ns] = items
	}
	fillMissingMD5(ctx, cl, m.Namespaces, per)
	rows := mergedRows(m, mergeConfigItems(m.Namespaces, per), true)
	total := int64(len(rows))
	start := (page - 1) * pageSize
	if start > len(rows) {
		start = len(rows)
	}
	end := start + pageSize
	if end > len(rows) {
		end = len(rows)
	}
	resp.OK(c, resp.PageData{List: rows[start:end], Total: total, Page: page, PageSize: pageSize})
}

// MergedNSDetail GET /api/nacos/:id/merged-ns/:mid/config?data_id=&group=
//
// 正文取主侧，但每一侧的内容与 md5 都带回去：不一致时界面要能看清差在哪、并能直接用另一侧。
func (h *Handler) MergedNSDetail(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	m, ok := h.mergedByParam(c, conn.ID)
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
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout*2)
	defer cancel()

	sides := make([]mergedSource, 0, len(m.Namespaces))
	detail := model.NacosConfigDetail{DataID: dataID, Group: group}
	primary := false
	for _, ns := range m.Namespaces {
		side := mergedSource{Namespace: ns}
		d, err := fetchConfigDetail(ctx, cl, ns, dataID, group)
		if err != nil {
			side.Error = err.Error()
		} else {
			side.Exists = true
			side.MD5 = d.MD5
			side.Type = d.Type
			side.Content = d.Content
			if !primary {
				detail = d
				primary = true
			}
		}
		sides = append(sides, side)
	}
	if !primary {
		resp.Fail(c, resp.CodeInternal, "读取配置失败: "+firstErr(sides))
		return
	}
	resp.OK(c, gin.H{
		"data_id":  detail.DataID,
		"group":    detail.Group,
		"type":     detail.Type,
		"app_name": detail.AppName,
		"md5":      detail.MD5,
		"content":  detail.Content,
		"state":    mergeState(sides),
		"sides":    sides,
	})
}

type mergedPublishReq struct {
	DataID  string `json:"data_id" binding:"required"`
	Group   string `json:"group" binding:"required"`
	Content string `json:"content"`
	Type    string `json:"type"`
	AppName string `json:"app_name"`
}

// MergedNSPublish POST /api/nacos/:id/merged-ns/:mid/config
//
// 写所有成员；任何一侧失败都整体报错（并点名是哪一侧）——静默半成功是最坏结果。
// 新配置发布成功后自动进入收录清单，否则界面看不到它。
func (h *Handler) MergedNSPublish(c *gin.Context) {
	conn, ok := h.getByID(c)
	if !ok {
		return
	}
	m, ok := h.mergedByParam(c, conn.ID)
	if !ok {
		return
	}
	var req mergedPublishReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	cl, err := h.open(conn)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout*2)
	defer cancel()

	dataID := strings.TrimSpace(req.DataID)
	group := strings.TrimSpace(req.Group)
	// 只能编辑已收录的配置：合并空间不提供"新建"，否则一次发布就会在成员里凭空造出配置
	found := false
	for i := range m.Items {
		if m.Items[i].DataID == dataID && m.Items[i].Group == group {
			m.Items[i].Visible = true
			m.Items[i].Type = strings.TrimSpace(req.Type)
			found = true
		}
	}
	if !found {
		resp.Fail(c, resp.CodeBadRequest, "合并空间里没有这条配置，不能在这里新建；请到对应命名空间新建后再引入")
		return
	}
	failed := make([]string, 0)
	for _, ns := range m.Namespaces {
		if err := publishConfig(ctx, cl, ns, dataID, group, req.Content, strings.TrimSpace(req.Type), req.AppName); err != nil {
			failed = append(failed, nsLabel(ns)+"："+err.Error())
		}
	}
	if len(failed) > 0 {
		resp.Fail(c, resp.CodeInternal, "未全部发布成功（"+strings.Join(failed, "；")+"）")
		return
	}
	if err := h.repo.UpdateMerged(m); err != nil {
		resp.Fail(c, resp.CodeInternal, "已发布到所有命名空间，但收录清单保存失败")
		return
	}
	resp.OK(c, gin.H{"published": len(m.Namespaces)})
}
