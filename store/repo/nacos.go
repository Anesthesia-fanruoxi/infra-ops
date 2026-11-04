package repo

import (
	"database/sql"
	"encoding/json"
	"fmt"

	"infra-ops/model"
	"infra-ops/store"
)

// NacosRepo Nacos 连接配置的数据存取。
type NacosRepo struct{}

func NewNacosRepo() *NacosRepo { return &NacosRepo{} }

// nacosConnCols 列表查询列（不含密码密文）。
const nacosConnCols = "id,name,address,username,namespace,remark,created_at,updated_at"

// List 分页查询 Nacos 连接配置。
func (r *NacosRepo) List(keyword string, page, pageSize int) ([]model.NacosConnView, int64, error) {
	where := ""
	args := []interface{}{}
	if keyword != "" {
		where = "WHERE name LIKE ? OR address LIKE ? OR username LIKE ? OR remark LIKE ?"
		kw := "%" + keyword + "%"
		args = append(args, kw, kw, kw, kw)
	}

	var total int64
	if err := store.DB.QueryRow("SELECT COUNT(*) FROM nacos_conns "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("nacos count: %w", err)
	}

	offset := (page - 1) * pageSize
	q := "SELECT " + nacosConnCols + ",encrypted_secret FROM nacos_conns " + where + " ORDER BY id DESC LIMIT ? OFFSET ?"
	rows, err := store.DB.Query(q, append(args, pageSize, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("nacos list: %w", err)
	}
	defer rows.Close()

	items := []model.NacosConnView{}
	for rows.Next() {
		var v model.NacosConnView
		var secret []byte
		if err := rows.Scan(&v.ID, &v.Name, &v.Address, &v.Username, &v.Namespace, &v.Remark,
			&v.CreatedAt, &v.UpdatedAt, &secret); err != nil {
			return nil, 0, fmt.Errorf("nacos scan: %w", err)
		}
		v.HasPassword = len(secret) > 0
		items = append(items, v)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// GetByID 按 ID 查询，含密码密文（仅供后端内部解密使用）。
func (r *NacosRepo) GetByID(id int64) (*model.NacosConn, error) {
	c := &model.NacosConn{}
	err := store.DB.QueryRow(
		"SELECT id,name,address,username,encrypted_secret,namespace,remark,created_at,updated_at FROM nacos_conns WHERE id=?",
		id,
	).Scan(&c.ID, &c.Name, &c.Address, &c.Username, &c.EncryptedSecret, &c.Namespace, &c.Remark, &c.CreatedAt, &c.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("nacos get: %w", err)
	}
	return c, nil
}

// Create 新增连接配置。
func (r *NacosRepo) Create(c *model.NacosConn) (int64, error) {
	res, err := store.DB.Exec(
		"INSERT INTO nacos_conns(name,address,username,encrypted_secret,namespace,remark) VALUES(?,?,?,?,?,?)",
		c.Name, c.Address, c.Username, c.EncryptedSecret, c.Namespace, c.Remark,
	)
	if err != nil {
		if isUniqueErr(err) {
			return 0, fmt.Errorf("duplicate name: %w", err)
		}
		return 0, fmt.Errorf("nacos create: %w", err)
	}
	return res.LastInsertId()
}

// Update 更新连接配置；EncryptedSecret 为 nil 时保留原密码。
func (r *NacosRepo) Update(id int64, c *model.NacosConn) error {
	if c.EncryptedSecret != nil {
		_, err := store.DB.Exec(
			"UPDATE nacos_conns SET name=?,address=?,username=?,encrypted_secret=?,namespace=?,remark=?,updated_at=datetime('now','localtime') WHERE id=?",
			c.Name, c.Address, c.Username, c.EncryptedSecret, c.Namespace, c.Remark, id,
		)
		return err
	}
	_, err := store.DB.Exec(
		"UPDATE nacos_conns SET name=?,address=?,username=?,namespace=?,remark=?,updated_at=datetime('now','localtime') WHERE id=?",
		c.Name, c.Address, c.Username, c.Namespace, c.Remark, id,
	)
	return err
}

// Delete 删除连接配置。
func (r *NacosRepo) Delete(id int64) error {
	_, err := store.DB.Exec("DELETE FROM nacos_conns WHERE id=?", id)
	return err
}

// ---- 合并命名空间（虚拟，只在工具里存在） ----

const nacosMergedCols = "id,conn_id,name,namespaces,items,remark,created_at,updated_at"

// scanMerged 把一行读成结构体；namespaces / items 是 JSON 列，解析失败时按空值处理，
// 宁可少显示一条，也不要因为一行坏数据让整个列表打不开。
func scanMerged(scan func(dest ...interface{}) error) (*model.NacosMergedNamespace, error) {
	var m model.NacosMergedNamespace
	var nss, items string
	if err := scan(&m.ID, &m.ConnID, &m.Name, &nss, &items, &m.Remark, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(nss), &m.Namespaces)
	_ = json.Unmarshal([]byte(items), &m.Items)
	if m.Namespaces == nil {
		m.Namespaces = []string{}
	}
	if m.Items == nil {
		m.Items = []model.NacosMergedItem{}
	}
	return &m, nil
}

// ListMerged 取某连接下的全部合并命名空间。
func (r *NacosRepo) ListMerged(connID int64) ([]model.NacosMergedNamespace, error) {
	rows, err := store.DB.Query("SELECT "+nacosMergedCols+" FROM nacos_merged_ns WHERE conn_id=? ORDER BY id", connID)
	if err != nil {
		return nil, fmt.Errorf("nacos merged list: %w", err)
	}
	defer rows.Close()
	out := make([]model.NacosMergedNamespace, 0)
	for rows.Next() {
		m, err := scanMerged(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("nacos merged scan: %w", err)
		}
		out = append(out, *m)
	}
	return out, nil
}

// GetMerged 取单个合并命名空间。
func (r *NacosRepo) GetMerged(id int64) (*model.NacosMergedNamespace, error) {
	row := store.DB.QueryRow("SELECT "+nacosMergedCols+" FROM nacos_merged_ns WHERE id=?", id)
	m, err := scanMerged(row.Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("nacos merged get: %w", err)
	}
	return m, nil
}

func marshalJSON(v interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// CreateMerged 新建合并命名空间（条目可以为空，之后再引入）。
func (r *NacosRepo) CreateMerged(m *model.NacosMergedNamespace) (int64, error) {
	res, err := store.DB.Exec(
		"INSERT INTO nacos_merged_ns (conn_id,name,namespaces,items,remark) VALUES (?,?,?,?,?)",
		m.ConnID, m.Name, marshalJSON(m.Namespaces), marshalJSON(m.Items), m.Remark,
	)
	if err != nil {
		return 0, fmt.Errorf("nacos merged create: %w", err)
	}
	return res.LastInsertId()
}

// UpdateMerged 改名 / 改成员 / 改条目编排。
func (r *NacosRepo) UpdateMerged(m *model.NacosMergedNamespace) error {
	_, err := store.DB.Exec(
		"UPDATE nacos_merged_ns SET name=?,namespaces=?,items=?,remark=?,updated_at=datetime('now','localtime') WHERE id=?",
		m.Name, marshalJSON(m.Namespaces), marshalJSON(m.Items), m.Remark, m.ID,
	)
	if err != nil {
		return fmt.Errorf("nacos merged update: %w", err)
	}
	return nil
}

// DeleteMerged 删除合并命名空间条目（只删工具里的这份记录，Nacos 侧的配置一份不动）。
func (r *NacosRepo) DeleteMerged(id int64) error {
	_, err := store.DB.Exec("DELETE FROM nacos_merged_ns WHERE id=?", id)
	return err
}
