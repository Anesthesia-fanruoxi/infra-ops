// Package nacos Nacos 套件的执行契约：蓝图、阶段脚本、角色规划。
//
// 依赖方向（铁律）：只依赖 model 与 store/stackkit，绝不 import store 包。
package nacos

import (
	"infra-ops/model"
	"infra-ops/store/stackkit"
)

// Driver Nacos 驱动（单模式 cluster）。
type Driver struct{}

// New 建驱动（装配表登记用）。
func New() *Driver { return &Driver{} }

// Key 套件唯一键（与蓝图 key 一致）。
func (d *Driver) Key() string { return "nacos" }

// Phase 阶段脚本：cluster 一枚 node 脚本（内联注入建库 SQL 素材）。
func (d *Driver) Phase(mode, phase string) (stackkit.PhaseFile, bool) {
	if phase != stackkit.PhaseNode || mode != "cluster" {
		return stackkit.PhaseFile{}, false
	}
	return stackkit.PhaseFile{
		Path: "stacks/nacos/scripts/node.sh",
		Assets: map[string]string{
			"NACOS_SQL": "stacks/nacos/configs/nacos-init.sql",
		},
	}, true
}

// Pipeline Nacos 无多阶段流水线（空 = 走传统 node→bootstrap 单步流程）。
func (d *Driver) Pipeline(string) []model.StackPhase { return nil }

// Blueprint 套件蓝图（原 store/builtin_stacks.go 字面量原样迁入）。
func (d *Driver) Blueprint() model.StackBlueprint {
	return model.StackBlueprint{
		Key:            "nacos",
		Name:           "Nacos",
		Category:       "service",
		Description:    "一次成型部署 Nacos 集群。集群必须指定一个已有的 MySQL（平台不会自动创建 MySQL 实例），只需提供连接地址；平台会用该连接的管理员账号自动建库、建应用账号并初始化 nacos 表结构。指定一台引导节点，其余节点经 NACOS_SERVERS（全节点 ip:port）组集群；host 网络，控制台/gRPC 端口直通宿主机。",
		RequiresDocker: true,
		Modes: []model.StackMode{
			{
				Key: "cluster", Label: "集群",
				Description: "1 引导节点（初始化库表）+ N 成员，全节点写同一个外部 MySQL（地址必填），NACOS_SERVERS 自动枚举全部节点，NACOS_AUTH_TOKEN 全节点一致。",
				MinHosts:    1, HostHint: "至少 1 台；多节点请指定一台引导节点（由它初始化 nacos 表结构）",
				AssignMaster: true, DefaultHomeDir: "/data/nacos",
			},
		},
		SharedVars: []model.StackVar{
			{Name: "image", Label: "Nacos 镜像", Default: "nacos/nacos-server:v2.3.2", Required: true},
			{Name: "cluster_name", Label: "集群名", Default: "nacos-cluster", Required: true},
			// 全节点必须一致的凭据一律 AutoGen：平台只在创建时生成一次并落库，
			// 各节点渲染拿同一个值；留给用户填固定默认值等于把口令写在文档里。
			{Name: "nacos_token", Label: "Nacos Auth Token（留空自动生成 32 位）", AutoGen: "secret32"},
			// MySQL 必须复用已有实例：db_conn 选平台连接（值=连接 ID），留空则手填地址。
			// 地址只写 host[:port]，库名由脚本固定为 nacos；不提供 mysql_image / root_password
			// 这类自建参数 —— 集群部署不允许平台顺手拉起一个 MySQL 容器。
			{Name: "db_conn", Label: "MySQL 连接（选平台连接，留空则手动填写地址）", Type: "mysql"},
			{Name: "db_host", Label: "MySQL 地址（host[:port]）", Default: "", Required: true},
			// 端口是平台的内部变量：db_conn 选中连接时由后端按连接展开，手填时从 db_host 的
			// ":port" 后缀拆出；表单不出现，脚本也只读 {{db_port}}，不再自己切分地址。
			{Name: "db_port", Label: "MySQL 端口（自动带出，默认 3306）", Default: "3306", Required: true, Type: "hidden"},
			// 建库建账号需要高权限账号；选了平台连接时后两项由平台自动带出
			{Name: "db_admin_user", Label: "MySQL 管理员账号（自动建库/建账号用）", Default: "root"},
			{Name: "db_admin_password", Label: "MySQL 管理员密码（复用平台连接时自动带出）"},
			// 业务账号：Nacos 用它连库，权限收在 nacos 库内
			{Name: "db_username", Label: "Nacos 数据库账号", Default: "nacos", Required: true},
			{Name: "db_password", Label: "Nacos 数据库密码（留空自动生成 32 位）", AutoGen: "secret32"},
			// 控制台账号 nacos 的密码（写入 users 表的 bcrypt 哈希）
			{Name: "console_password", Label: "Nacos 控制台密码（账号 nacos，留空自动生成）", AutoGen: "secret32"},
			{Name: "console_password_hash", Label: "控制台密码哈希（自动生成，无需填写）", Type: "hidden", AutoGen: "bcrypt:console_password"},
			// 自建镜像仓库（选填）：前端渲染「自建仓库」下拉，与部署中心 hub 镜像源同源；
			// 选中后平台统一预热并改写全部镜像参数（引擎 privatizeImages 消费本键）
			{Name: "image_registry", Label: "镜像仓库（自建，选填）", Type: "registry", Default: ""},
		},
		HostVars: []model.StackVar{
			{Name: "port", Label: "Nacos HTTP 端口", Default: "8848", Required: true},
			{Name: "home_dir", Label: "服务主目录", Default: "/data/nacos", Required: true},
		},
	}
}
