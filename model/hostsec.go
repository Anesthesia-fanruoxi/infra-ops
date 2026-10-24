package model

// HostsecReport 主机安全审计报告：一次只读采集的留痕。
//
// findings 存 JSON 数组（[]hostsec Finding 的序列化），不拆列——发现项的结构
// 会随规则演进（加字段），拆列每加一项就是一次迁移；整块 JSON 读取方只有
// 平台自己（报告页 / AI 解读），演进成本最低。保留期 v1 不清理（报告体量小）。
// 原始采集文本不放这里——按主机快照表（hostsec_snapshots）单独存，见 HostsecSnapshot。
type HostsecReport struct {
	ID        int64  `json:"id"`
	HostID    int64  `json:"host_id"`
	HostName  string `json:"host_name"`
	HostIP    string `json:"host_ip"`
	OS        string `json:"os"`
	Findings  string `json:"findings"` // JSON 数组字符串
	CreatedAt string `json:"created_at"`
}

// HostsecSnapshot 按主机的原始采集快照（hostsec_snapshots）：一个主机一行，
// 每次体检 UPSERT 覆盖（用户口径「每次分析先清空重新采集、落库」）。
// AI 解读发送「本表落库文本 + 主机信息（host_name/host_ip/os）」，让分析有上下文。
type HostsecSnapshot struct {
	HostID    int64  `json:"host_id"`
	HostName  string `json:"host_name"`
	HostIP    string `json:"host_ip"`
	OS        string `json:"os"`
	Raw       string `json:"-"` // 原始分段文本（===段名=== 原文，写库前封顶 512KB）
	UpdatedAt string `json:"updated_at"`
}

// HostsecFusion 多主机融合分析记录。
//
// 与分析报告分开存：融合报告的主体是「跨机对比结论」，一旦涉及的主机变了就没有复现意义，
// 所以按「当时选了哪几台」整份留存，而不是像单机报告那样按主机索引。
// 列表页不取 content（一篇几千字，几十条就很重），只在打开详情时读。
type HostsecFusion struct {
	ID        int64  `json:"id"`
	HostIDs   string `json:"host_ids"`   // JSON 数组
	HostNames string `json:"host_names"` // 逗号分隔，列表展示用
	HostCount int    `json:"host_count"`
	Content   string `json:"content,omitempty"`
	CreatedAt string `json:"created_at"`
}
