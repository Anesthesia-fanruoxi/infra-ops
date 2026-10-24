// hostsec.go 主机安全审计报告（hostsec_reports）的读写。
//
// 只有三件事：留一份报告、按主机翻历史、取单份详情。没有更新语义——
// 报告是采集时点的快照，改历史报告没有意义。
package repo

import (
	"database/sql"
	"fmt"

	"infra-ops/model"
	"infra-ops/store"
)

// HostsecReportRepo 主机安全审计报告的数据存取。
type HostsecReportRepo struct{}

func NewHostsecReportRepo() *HostsecReportRepo { return &HostsecReportRepo{} }

const hostsecReportCols = "id,host_id,host_name,host_ip,os,findings,created_at"

// Add 落一份报告，返回 id。
func (r *HostsecReportRepo) Add(m *model.HostsecReport) (int64, error) {
	res, err := store.DB.Exec(
		"INSERT INTO hostsec_reports(host_id,host_name,host_ip,os,findings) VALUES(?,?,?,?,?)",
		m.HostID, m.HostName, m.HostIP, m.OS, m.Findings)
	if err != nil {
		return 0, fmt.Errorf("hostsec report add: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("hostsec report lastid: %w", err)
	}
	return id, nil
}

// ListByHost 某主机的报告历史（新→旧，limit 防翻爆）。
func (r *HostsecReportRepo) ListByHost(hostID int64, limit int) ([]model.HostsecReport, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := store.DB.Query(
		"SELECT "+hostsecReportCols+" FROM hostsec_reports WHERE host_id=? ORDER BY id DESC LIMIT ?",
		hostID, limit)
	if err != nil {
		return nil, fmt.Errorf("hostsec report list: %w", err)
	}
	defer rows.Close()
	var out []model.HostsecReport
	for rows.Next() {
		var m model.HostsecReport
		if err := rows.Scan(&m.ID, &m.HostID, &m.HostName, &m.HostIP, &m.OS, &m.Findings, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("hostsec report scan: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetByID 单份详情；没有时返回 (nil, nil)（调用方按「不存在」处理）。
func (r *HostsecReportRepo) GetByID(id int64) (*model.HostsecReport, error) {
	row := store.DB.QueryRow("SELECT "+hostsecReportCols+" FROM hostsec_reports WHERE id=?", id)
	var m model.HostsecReport
	err := row.Scan(&m.ID, &m.HostID, &m.HostName, &m.HostIP, &m.OS, &m.Findings, &m.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("hostsec report get: %w", err)
	}
	return &m, nil
}

// ---------------- 按主机的原始采集快照（hostsec_snapshots） ----------------

// SaveSnapshot UPSERT 某主机的原始采集快照：每次体检覆盖旧数据（用户口径
// 「每次分析先清空重新采集、落库」——清空语义即覆盖写）。
func (r *HostsecReportRepo) SaveSnapshot(s *model.HostsecSnapshot) error {
	_, err := store.DB.Exec(
		`INSERT INTO hostsec_snapshots(host_id,host_name,host_ip,os,raw,updated_at)
		 VALUES(?,?,?,?,?,datetime('now','localtime'))
		 ON CONFLICT(host_id) DO UPDATE SET
		   host_name=excluded.host_name, host_ip=excluded.host_ip, os=excluded.os,
		   raw=excluded.raw, updated_at=excluded.updated_at`,
		s.HostID, s.HostName, s.HostIP, s.OS, s.Raw)
	if err != nil {
		return fmt.Errorf("hostsec snapshot save: %w", err)
	}
	return nil
}

// GetSnapshot 取某主机的快照；没有时返回 (nil, nil)。
func (r *HostsecReportRepo) GetSnapshot(hostID int64) (*model.HostsecSnapshot, error) {
	row := store.DB.QueryRow(
		"SELECT host_id,host_name,host_ip,os,raw,updated_at FROM hostsec_snapshots WHERE host_id=?", hostID)
	var s model.HostsecSnapshot
	err := row.Scan(&s.HostID, &s.HostName, &s.HostIP, &s.OS, &s.Raw, &s.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("hostsec snapshot get: %w", err)
	}
	return &s, nil
}

// ---------------- 多主机融合分析记录 ----------------

const fusionCols = "id,host_ids,host_names,host_count,created_at"

// AddFusion 落一份融合分析记录。
func (r *HostsecReportRepo) AddFusion(m *model.HostsecFusion) (int64, error) {
	res, err := store.DB.Exec(
		`INSERT INTO hostsec_fusion_reports (host_ids,host_names,host_count,content) VALUES (?,?,?,?)`,
		m.HostIDs, m.HostNames, m.HostCount, m.Content)
	if err != nil {
		return 0, fmt.Errorf("保存融合分析失败: %w", err)
	}
	return res.LastInsertId()
}

// ListFusions 最近的融合记录（**不取 content**：一篇几千字，列表页用不到）。
func (r *HostsecReportRepo) ListFusions(limit int) ([]model.HostsecFusion, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := store.DB.Query(
		`SELECT `+fusionCols+` FROM hostsec_fusion_reports ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("查询融合记录失败: %w", err)
	}
	defer rows.Close()
	out := []model.HostsecFusion{}
	for rows.Next() {
		var m model.HostsecFusion
		if err := rows.Scan(&m.ID, &m.HostIDs, &m.HostNames, &m.HostCount, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetFusion 取单份融合记录的完整内容。
func (r *HostsecReportRepo) GetFusion(id int64) (*model.HostsecFusion, error) {
	var m model.HostsecFusion
	err := store.DB.QueryRow(
		`SELECT id,host_ids,host_names,host_count,content,created_at FROM hostsec_fusion_reports WHERE id=?`, id).
		Scan(&m.ID, &m.HostIDs, &m.HostNames, &m.HostCount, &m.Content, &m.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("融合记录不存在")
		}
		return nil, err
	}
	return &m, nil
}

// DeleteFusion 删除一条融合记录。
func (r *HostsecReportRepo) DeleteFusion(id int64) error {
	res, err := store.DB.Exec(`DELETE FROM hostsec_fusion_reports WHERE id=?`, id)
	if err != nil {
		return fmt.Errorf("删除融合记录失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("融合记录不存在")
	}
	return nil
}
