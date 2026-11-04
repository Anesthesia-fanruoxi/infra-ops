package powerjob

import (
	"infra-ops/model"
	"infra-ops/store/stackkit"
)

// PlanRoles PowerJob 角色规划（原 api/stack/stack_plan_generic.go 的 powerjob case 原样搬入）：
// 引导节点负责首个 server 启动时的库表初始化；数据库必须是外部已有 MySQL，
// 任何节点都不承载 MySQL。
func (d *Driver) PlanRoles(in stackkit.PlanInput) (model.RolePlan, error) {
	plan := in.NewPlan()
	if in.Mode != "cluster" {
		in.FallbackMasterMember()
		return plan, nil
	}
	if in.Get("db_host") == "" && in.Get("db_conn") == "" {
		in.Roles.Warn("尚未指定 MySQL 地址：集群部署必须使用已有 MySQL（平台不会自动创建实例）")
	}
	in.Roles.AddAt("powerjob", "boot", "引导节点（首个 server，初始化表结构）", "", in.Src(), in.Roles.Boot)
	in.Roles.AddRest("powerjob", "server", "Server 成员")
	return plan, nil
}
