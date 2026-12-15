// Package repo 承载各业务实体的 SQLite 存取仓库（仓库层），
// 通过顶层 store.DB 全局连接访问数据库。
package repo

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"

	"infra-ops/model"
	"infra-ops/store"
)

// HostRepo 主机表数据仓库。
type HostRepo struct{}

func NewHostRepo() *HostRepo {
	return &HostRepo{}
}

// GetByID 按 ID 查询单台主机。
func (r *HostRepo) GetByID(id int64) (*model.Host, error) {
	h := &model.Host{}
	var lastCheckAt sql.NullString
	err := store.DB.QueryRow(
		`SELECT id,name,ip,port,tag,tags,remark,credential_id,status,latency_ms,info_json,last_check_at,created_at,updated_at
		 FROM hosts WHERE id=?`, id,
	).Scan(&h.ID, &h.Name, &h.IP, &h.Port, &h.Tag, &h.Tags, &h.Remark, &h.CredentialID,
		&h.Status, &h.LatencyMs, &h.InfoJSON, &lastCheckAt, &h.CreatedAt, &h.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("host get: %w", err)
	}
	h.LastCheckAt = lastCheckAt.String
	return h, nil
}

// List 主机列表：支持按主机名/IP 排序（IP 按数值八位组比较），默认主机名升序。
// keyword 为全局关键字（名称 / IP / 巡检主机名 OR 匹配，作用于全库再分页）；
// name、ip 仍是精确列模糊条件（AND），供旧调用方兼容。
func (r *HostRepo) List(tag, status, name, ip, keyword, sortBy, order string, page, pageSize int) ([]model.Host, int64, error) {
	where, args := buildHostWhere(tag, status, name, ip, keyword)

	var total int64
	if err := store.DB.QueryRow("SELECT COUNT(*) FROM hosts "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("host count: %w", err)
	}

	// 规模为几十~几百台：过滤后取全量，内存排序再分页，保证 IP 数值序
	query := `SELECT id,name,ip,port,tag,tags,remark,credential_id,status,latency_ms,info_json,last_check_at,created_at,updated_at
	          FROM hosts ` + where
	rows, err := store.DB.Query(query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("host list: %w", err)
	}
	defer rows.Close()

	items := make([]model.Host, 0, total)
	for rows.Next() {
		var h model.Host
		if err := scanHost(rows, &h); err != nil {
			return nil, 0, fmt.Errorf("host scan: %w", err)
		}
		items = append(items, h)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	SortHosts(items, sortBy, order)

	// pageSize<=0 表示不分页：主机台账前端一次全量渲染（all=1），只排序不切片
	if pageSize <= 0 {
		return items, total, nil
	}
	offset := (page - 1) * pageSize
	if offset >= len(items) {
		return []model.Host{}, total, nil
	}
	end := offset + pageSize
	if end > len(items) {
		end = len(items)
	}
	return items[offset:end], total, nil
}

// SortHosts 就地排序主机：sortBy 为 name（默认）或 ip；order 为 asc（默认）或 desc。
func SortHosts(items []model.Host, sortBy, order string) {
	desc := order == "desc"
	less := func(a, b model.Host) bool { return a.ID < b.ID }
	switch sortBy {
	case "ip":
		less = func(a, b model.Host) bool {
			x, y := ipKey(a.IP), ipKey(b.IP)
			if x == nil || y == nil {
				return y == nil && x != nil // 非法 IP 排最后
			}
			for i := 0; i < 4; i++ {
				if x[i] != y[i] {
					return x[i] < y[i]
				}
			}
			return a.ID < b.ID
		}
	default: // name
		less = func(a, b model.Host) bool {
			x, y := strings.ToLower(a.Name), strings.ToLower(b.Name)
			if x == y {
				return a.ID < b.ID
			}
			return x < y
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if desc {
			return less(items[j], items[i])
		}
		return less(items[i], items[j])
	})
}

// ipKey 解析 IPv4 为 4 字节键；非法返回 nil。
func ipKey(s string) []byte {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil || ip.To4() == nil {
		return nil
	}
	return ip.To4()
}

// Create 新建主机，返回自增 ID。
func (r *HostRepo) Create(h *model.Host) (int64, error) {
	res, err := store.DB.Exec(
		`INSERT INTO hosts(name,ip,port,tag,tags,remark,credential_id) VALUES(?,?,?,?,?,?,?)`,
		h.Name, h.IP, h.Port, h.Tag, h.Tags, h.Remark, h.CredentialID,
	)
	if err != nil {
		if isUniqueErr(err) {
			// 保留底层 UNIQUE 原文，供上层区分是 ip+port 还是历史 name 冲突
			return 0, fmt.Errorf("duplicate host: %w", err)
		}
		return 0, fmt.Errorf("host create: %w", err)
	}
	return res.LastInsertId()
}

// Update 更新主机基础信息与凭据绑定。
func (r *HostRepo) Update(id int64, name, ip string, port int, tag, tags, remark string, credentialID int64) error {
	_, err := store.DB.Exec(
		`UPDATE hosts SET name=?, ip=?, port=?, tag=?, tags=?, remark=?, credential_id=?, updated_at=datetime('now','localtime') WHERE id=?`,
		name, ip, port, tag, tags, remark, credentialID, id,
	)
	if err != nil && isUniqueErr(err) {
		return fmt.Errorf("duplicate host: %w", err)
	}
	return err
}

// UpdateProbeResult 更新探测结果：状态/延迟/详情 JSON。
func (r *HostRepo) UpdateProbeResult(id int64, status string, latencyMs int, infoJSON string) error {
	_, err := store.DB.Exec(
		`UPDATE hosts SET status=?, latency_ms=?, info_json=?, last_check_at=datetime('now','localtime'), updated_at=datetime('now','localtime') WHERE id=?`,
		status, latencyMs, infoJSON, id,
	)
	return err
}

// Rename 仅改名，重名由数据库 UNIQUE 约束拦截。
func (r *HostRepo) Rename(id int64, name string) error {
	_, err := store.DB.Exec(
		`UPDATE hosts SET name=?, updated_at=datetime('now','localtime') WHERE id=?`,
		name, id,
	)
	return err
}

// Delete 删除主机记录。
func (r *HostRepo) Delete(id int64) error {
	_, err := store.DB.Exec("DELETE FROM hosts WHERE id=?", id)
	return err
}

// CountAll 统计总数及在线/离线/未验证数量。
func (r *HostRepo) CountAll() (total, online, offline, unverified int64, err error) {
	err = store.DB.QueryRow("SELECT COUNT(*), COALESCE(SUM(CASE WHEN status='online' THEN 1 ELSE 0 END),0), COALESCE(SUM(CASE WHEN status='offline' THEN 1 ELSE 0 END),0), COALESCE(SUM(CASE WHEN status='unverified' THEN 1 ELSE 0 END),0) FROM hosts").
		Scan(&total, &online, &offline, &unverified)
	return
}

// CountByTag counts hosts by tag.
func (r *HostRepo) CountByTag() (map[string]int, error) {
	rows, err := store.DB.Query("SELECT tag, COUNT(*) FROM hosts GROUP BY tag")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]int)
	for rows.Next() {
		var tag string
		var count int
		if err := rows.Scan(&tag, &count); err != nil {
			return nil, err
		}
		result[tag] = count
	}
	return result, rows.Err()
}

// ListAll 全量主机列表（不分页，按 ID 升序）。
func (r *HostRepo) ListAll() ([]model.Host, error) {
	rows, err := store.DB.Query(`SELECT id,name,ip,port,tag,tags,remark,credential_id,status,latency_ms,info_json,last_check_at,created_at,updated_at FROM hosts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []model.Host
	for rows.Next() {
		var h model.Host
		if err := scanHost(rows, &h); err != nil {
			return nil, err
		}
		items = append(items, h)
	}
	return items, rows.Err()
}

func buildHostWhere(tag, status, name, ip, keyword string) (string, []interface{}) {
	conditions := []string{}
	args := []interface{}{}
	if tagFilter := strings.TrimSpace(tag); tagFilter != "" {
		// 支持逗号分隔的多选（"web,db"）：任一命中即可。
		// 这里用**精确匹配**而不是 LIKE 模糊：下拉多选选的是枚举值，
		// 模糊匹配会让「web」把「web2」也带出来。
		var or []string
		for _, one := range strings.Split(tagFilter, ",") {
			one = strings.TrimSpace(one)
			if one == "" {
				continue
			}
			or = append(or, "(tag=? OR tags LIKE ?)")
			args = append(args, one, `%"`+one+`"%`) // tags 是 JSON 数组，元素带引号才能精确命中
		}
		if len(or) > 0 {
			conditions = append(conditions, "("+strings.Join(or, " OR ")+")")
		}
	}
	if status != "" {
		conditions = append(conditions, "status=?")
		args = append(args, status)
	}
	if kw := strings.TrimSpace(keyword); kw != "" {
		// 全局关键字：全库 OR 匹配台账名 / IP / 巡检主机名，再交给上层分页
		like := "%" + kw + "%"
		conditions = append(conditions,
			`(name LIKE ? OR ip LIKE ? OR IFNULL(json_extract(info_json, '$.hostname'), '') LIKE ?)`)
		args = append(args, like, like, like)
	} else {
		if name != "" {
			conditions = append(conditions, "name LIKE ?")
			args = append(args, "%"+strings.TrimSpace(name)+"%")
		}
		if ip != "" {
			conditions = append(conditions, "ip LIKE ?")
			args = append(args, "%"+strings.TrimSpace(ip)+"%")
		}
	}
	if len(conditions) == 0 {
		return "", args
	}
	return "WHERE " + joinConditions(conditions), args
}

func joinConditions(conds []string) string {
	result := conds[0]
	for i := 1; i < len(conds); i++ {
		result += " AND " + conds[i]
	}
	return result
}

type scanner interface {
	Scan(dest ...interface{}) error
}

func scanHost(s scanner, h *model.Host) error {
	var lastCheckAt sql.NullString
	err := s.Scan(&h.ID, &h.Name, &h.IP, &h.Port, &h.Tag, &h.Tags, &h.Remark, &h.CredentialID,
		&h.Status, &h.LatencyMs, &h.InfoJSON, &lastCheckAt, &h.CreatedAt, &h.UpdatedAt)
	if err != nil {
		return err
	}
	h.LastCheckAt = lastCheckAt.String
	return nil
}

// TagCount 一个标签及其主机数（下拉选项用）。
type TagCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// TagOptions 枚举所有标签并计数。
//
// 数据里有两份：`tag`（老的单值列）与 `tags`（JSON 数组）。两份都要算——
// 老主机只有 tag，新主机以 tags 为准，枚举时按名字合并计数。
func (r *HostRepo) TagOptions() ([]TagCount, error) {
	rows, err := store.DB.Query(`SELECT tag, tags FROM hosts`)
	if err != nil {
		return nil, fmt.Errorf("tag options: %w", err)
	}
	defer rows.Close()
	cnt := map[string]int{}
	for rows.Next() {
		var tag, tags string
		if err := rows.Scan(&tag, &tags); err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, t := range parseTagsJSON(tags) {
			if t = strings.TrimSpace(t); t != "" && !seen[t] {
				seen[t] = true
				cnt[t]++
			}
		}
		// tags 为空的老数据回落到 tag，避免同一条主机被算两次
		if len(seen) == 0 {
			if t := strings.TrimSpace(tag); t != "" {
				cnt[t]++
			}
		}
	}
	out := make([]TagCount, 0, len(cnt))
	for k, v := range cnt {
		out = append(out, TagCount{Name: k, Count: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count // 用得多的排前面
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// parseTagsJSON 解析 tags 列（JSON 数组字符串），坏数据不报错、按空处理。
func parseTagsJSON(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" || s == "[]" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil
	}
	return out
}
