// container_scan.go 容器镜像漏洞扫描（container_scans / container_scan_vulns）的读写。
//
// 一次扫描两阶段写库：开始时先落一行 running（页面能立刻看到「正在扫」），
// 结束时把摘要字段与明细一起覆盖。明细走单事务批量插入——上千行逐条 Exec 太慢，
// 而半截明细比没有更糟（用户会看到总数对不上）。
//
// ai_report 不在列表查询里返回：一份分析几十 KB，列表 60 条就是几 MB，
// 而列表页只需要摘要。详情（Get）才带原文。
package repo

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"infra-ops/model"
	"infra-ops/store"
)

// ContainerScanRepo 容器镜像扫描记录的数据存取。
type ContainerScanRepo struct{}

func NewContainerScanRepo() *ContainerScanRepo { return &ContainerScanRepo{} }

const containerScanCols = `id,registry_id,registry_name,image,repo,tag,digest,platform,
	os_family,os_version,status,error,ecosystems,
	engine,engine_version,db_updated_at,ai_at,
	CASE WHEN ai_report<>'' THEN 1 ELSE 0 END AS ai_ready,
	vuln_total,critical,high,medium,low,unknown,fixable,
	started_at,finished_at,duration_ms,created_at`

// scanRow 把一行 SELECT 结果读进 model（列顺序必须与 containerScanCols 一致）。
// ai_ready 用 int 接：SQLite 的 CASE 返回整数，直接扫进 bool 会报类型不匹配。
func scanRow(sc interface{ Scan(...any) error }, m *model.ContainerScan) error {
	var aiReady int
	if err := sc.Scan(&m.ID, &m.RegistryID, &m.RegistryName, &m.Image, &m.Repo, &m.Tag,
		&m.Digest, &m.Platform, &m.OSFamily, &m.OSVersion, &m.Status, &m.Error, &m.Ecosystems,
		&m.Engine, &m.EngineVersion, &m.DBUpdatedAt, &m.AIAt, &aiReady,
		&m.VulnTotal, &m.Critical, &m.High, &m.Medium, &m.Low, &m.Unknown, &m.Fixable,
		&m.StartedAt, &m.FinishedAt, &m.DurationMs, &m.CreatedAt); err != nil {
		return err
	}
	m.AIReady = aiReady > 0
	return nil
}

// Create 落一行「扫描中」，返回 id。
func (r *ContainerScanRepo) Create(m *model.ContainerScan) (int64, error) {
	res, err := store.DB.Exec(`INSERT INTO container_scans(
		registry_id,registry_name,image,repo,tag,digest,platform,
		os_family,os_version,ecosystems,status,engine,engine_version,db_updated_at,started_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,'running',?,?,?,?)`,
		m.RegistryID, m.RegistryName, m.Image, m.Repo, m.Tag, m.Digest, m.Platform,
		m.OSFamily, m.OSVersion, m.Ecosystems, m.Engine, m.EngineVersion, m.DBUpdatedAt, m.StartedAt)
	if err != nil {
		return 0, fmt.Errorf("container scan create: %w", err)
	}
	return res.LastInsertId()
}

// Finish 写入扫描结论（摘要 + 明细，单事务）。
// vulns 允许为空（干净镜像），此时只更新摘要。
func (r *ContainerScanRepo) Finish(m *model.ContainerScan, vulns []model.ContainerVuln) error {
	tx, err := store.DB.Begin()
	if err != nil {
		return fmt.Errorf("container scan finish begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`UPDATE container_scans SET
		digest=?,platform=?,os_family=?,os_version=?,status=?,error=?,ecosystems=?,
		engine=?,engine_version=?,db_updated_at=?,
		vuln_total=?,critical=?,high=?,medium=?,low=?,unknown=?,fixable=?,
		finished_at=?,duration_ms=? WHERE id=?`,
		m.Digest, m.Platform, m.OSFamily, m.OSVersion, m.Status, m.Error, m.Ecosystems,
		m.Engine, m.EngineVersion, m.DBUpdatedAt,
		m.VulnTotal, m.Critical, m.High, m.Medium, m.Low, m.Unknown, m.Fixable,
		m.FinishedAt, m.DurationMs, m.ID); err != nil {
		return fmt.Errorf("container scan finish update: %w", err)
	}

	if len(vulns) > 0 {
		stmt, err := tx.Prepare(`INSERT INTO container_scan_vulns(
			scan_id,vuln_id,aliases,pkg_name,pkg_path,installed,fixed,severity,cvss,
			title,primary_url,target,class,layer,ecosystem,relationship,description)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return fmt.Errorf("container scan finish prepare: %w", err)
		}
		defer stmt.Close()
		for _, v := range vulns {
			aliases, _ := json.Marshal(v.Aliases)
			if _, err := stmt.Exec(m.ID, v.VulnID, string(aliases), v.PkgName, v.PkgPath,
				v.Installed, v.Fixed, v.Severity, v.CVSS, v.Title, v.URL, v.Target, v.Class,
				v.Layer, v.Ecosystem, v.Relationship, v.Description); err != nil {
				return fmt.Errorf("container scan finish insert: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("container scan finish commit: %w", err)
	}
	return nil
}

// Fail 把一次扫描置为失败（保留 started_at，便于看卡了多久）。
func (r *ContainerScanRepo) Fail(id int64, msg, finishedAt string, durationMs int64) error {
	_, err := store.DB.Exec(
		`UPDATE container_scans SET status='error',error=?,finished_at=?,duration_ms=? WHERE id=?`,
		msg, finishedAt, durationMs, id)
	if err != nil {
		return fmt.Errorf("container scan fail: %w", err)
	}
	return nil
}

// SaveAI 保存一次 AI 分析结论（Markdown 原文 + 生成时间）。
func (r *ContainerScanRepo) SaveAI(id int64, report, at string) error {
	_, err := store.DB.Exec(
		"UPDATE container_scans SET ai_report=?,ai_at=? WHERE id=?", report, at, id)
	if err != nil {
		return fmt.Errorf("container scan save ai: %w", err)
	}
	return nil
}

// List 扫描历史（新→旧）。keyword 匹配镜像名与 tag。
func (r *ContainerScanRepo) List(registryID int64, keyword string, limit int) ([]model.ContainerScan, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := "SELECT " + containerScanCols + " FROM container_scans WHERE 1=1"
	args := []any{}
	if registryID > 0 {
		q += " AND registry_id=?"
		args = append(args, registryID)
	}
	if kw := strings.TrimSpace(keyword); kw != "" {
		q += " AND (image LIKE ? OR tag LIKE ?)"
		like := "%" + kw + "%"
		args = append(args, like, like)
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := store.DB.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("container scan list: %w", err)
	}
	defer rows.Close()
	out := []model.ContainerScan{}
	for rows.Next() {
		var m model.ContainerScan
		if err := scanRow(rows, &m); err != nil {
			return nil, fmt.Errorf("container scan list scan: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Get 单次扫描的摘要（含 AI 分析原文）与明细。
func (r *ContainerScanRepo) Get(id int64) (*model.ContainerScan, []model.ContainerVuln, error) {
	var m model.ContainerScan
	err := scanRow(store.DB.QueryRow("SELECT "+containerScanCols+" FROM container_scans WHERE id=?", id), &m)
	if err == sql.ErrNoRows {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("container scan get: %w", err)
	}
	// ai_report 单独取：列表查询不带它，详情这里补上（取不到就当没生成过）
	_ = store.DB.QueryRow("SELECT ai_report FROM container_scans WHERE id=?", id).Scan(&m.AIReport)

	rows, err := store.DB.Query(`SELECT id,scan_id,vuln_id,aliases,pkg_name,pkg_path,
		installed,fixed,severity,cvss,title,primary_url,target,class,layer,ecosystem,relationship,description
		FROM container_scan_vulns WHERE scan_id=?
		ORDER BY CASE severity WHEN 'CRITICAL' THEN 0 WHEN 'HIGH' THEN 1
			WHEN 'MEDIUM' THEN 2 WHEN 'LOW' THEN 3 ELSE 4 END, cvss DESC, pkg_name`, id)
	if err != nil {
		return nil, nil, fmt.Errorf("container scan vulns: %w", err)
	}
	defer rows.Close()
	vulns := []model.ContainerVuln{}
	for rows.Next() {
		var v model.ContainerVuln
		var aliases string
		if err := rows.Scan(&v.ID, &v.ScanID, &v.VulnID, &aliases, &v.PkgName, &v.PkgPath,
			&v.Installed, &v.Fixed, &v.Severity, &v.CVSS, &v.Title, &v.URL, &v.Target,
			&v.Class, &v.Layer, &v.Ecosystem, &v.Relationship, &v.Description); err != nil {
			return nil, nil, fmt.Errorf("container scan vulns scan: %w", err)
		}
		if aliases != "" {
			_ = json.Unmarshal([]byte(aliases), &v.Aliases)
		}
		vulns = append(vulns, v)
	}
	return &m, vulns, rows.Err()
}

// Delete 删除一次扫描（明细随摘要一起删，避免留下孤儿行）。
func (r *ContainerScanRepo) Delete(id int64) error {
	tx, err := store.DB.Begin()
	if err != nil {
		return fmt.Errorf("container scan delete begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM container_scan_vulns WHERE scan_id=?", id); err != nil {
		return fmt.Errorf("container scan delete vulns: %w", err)
	}
	if _, err := tx.Exec("DELETE FROM container_scans WHERE id=?", id); err != nil {
		return fmt.Errorf("container scan delete scan: %w", err)
	}
	return tx.Commit()
}

// PruneKeep 同一镜像只保留最近 keep 次扫描。
// tag 会反复重建，定期重扫会迅速堆历史；留最近几次足够做「两次扫描对比」。
func (r *ContainerScanRepo) PruneKeep(registryID int64, image string, keep int) error {
	if keep < 1 {
		keep = 10
	}
	sub := `SELECT id FROM container_scans WHERE registry_id=? AND image=?
		ORDER BY id DESC LIMIT -1 OFFSET ?`
	if _, err := store.DB.Exec(
		"DELETE FROM container_scan_vulns WHERE scan_id IN ("+sub+")", registryID, image, keep); err != nil {
		return fmt.Errorf("container scan prune vulns: %w", err)
	}
	if _, err := store.DB.Exec(
		"DELETE FROM container_scans WHERE id IN ("+sub+")", registryID, image, keep); err != nil {
		return fmt.Errorf("container scan prune scans: %w", err)
	}
	return nil
}
