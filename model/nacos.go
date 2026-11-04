package model

// NacosConn Nacos 连接配置（工具-Nacos）。
// Address 存完整接入地址（如 http://192.168.6.42:8848），后端在请求时统一补 /nacos 前缀，
// 这样使用者不用记「要不要带 /nacos」。
type NacosConn struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Address         string `json:"address"`
	Username        string `json:"username"`
	EncryptedSecret []byte `json:"-"` // 密码密文（永不下发前端）
	Namespace       string `json:"namespace"`
	Remark          string `json:"remark"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

// NacosConnView 列表视图：不含任何密码材料，只带「是否已配置密码」。
type NacosConnView struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Address     string `json:"address"`
	Username    string `json:"username"`
	Namespace   string `json:"namespace"`
	Remark      string `json:"remark"`
	HasPassword bool   `json:"has_password"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// NacosNamespace 命名空间（Nacos 控制台 /console/namespaces 的投影）。
type NacosNamespace struct {
	ID          string `json:"namespace"`
	ShowName    string `json:"namespace_show_name"`
	Desc        string `json:"namespace_desc"`
	ConfigCount int64  `json:"config_count"`
	Type        int    `json:"type"`
}

// NacosConfigItem 配置列表项（不含正文，正文按需拉取）。
// 不保留 Nacos 的 id：不同版本有数字/字符串两种形态，而列表与详情定位只用 dataId + group。
//
// Content 只在后端内部使用：Nacos 2.x 的检索接口会顺带把正文一起回给我们，而 md5 字段
// 却可能是 null（见 fetchConfigPage）。用正文本地算 md5 才能判一致性，正文本身不下发前端。
type NacosConfigItem struct {
	DataID  string `json:"data_id"`
	Group   string `json:"group"`
	Tenant  string `json:"tenant"`
	Type    string `json:"type"`
	AppName string `json:"app_name"`
	MD5     string `json:"md5"`
	Content string `json:"-"`
}

// NacosConfigDetail 单条配置详情（含正文）。
type NacosConfigDetail struct {
	DataID  string `json:"data_id"`
	Group   string `json:"group"`
	Tenant  string `json:"tenant"`
	Type    string `json:"type"`
	AppName string `json:"app_name"`
	MD5     string `json:"md5"`
	Content string `json:"content"`
}

// NacosMergedItem 合并命名空间收录的一个条目。
// Visible / Sort 只影响工具里的显示编排，与 Nacos 侧的配置没有任何关系。
type NacosMergedItem struct {
	DataID  string `json:"data_id"`
	Group   string `json:"group"`
	Type    string `json:"type"`
	Visible bool   `json:"visible"`
	Sort    int    `json:"sort"`
}

// NacosMergedNamespace 合并命名空间：只存在于工具里的虚拟命名空间。
// Namespaces 是成员（Nacos 里真实的命名空间，第一个视为主侧），Items 是引入的条目集合。
type NacosMergedNamespace struct {
	ID         int64             `json:"id"`
	ConnID     int64             `json:"conn_id"`
	Name       string            `json:"name"`
	Namespaces []string          `json:"namespaces"`
	Items      []NacosMergedItem `json:"items"`
	Remark     string            `json:"remark"`
	CreatedAt  string            `json:"created_at"`
	UpdatedAt  string            `json:"updated_at"`
}
