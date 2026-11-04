package nacos

import (
	"infra-ops/store/stackkit"
)

// endpoint.go：Nacos 接入端点（docs/单模式套件方案.md · N3）。
//
//	cluster —— 每台一条控制台入口（http://<ip>:8848/nacos/，web）。
//
// 数据库是集群外的已有 MySQL（套件不创建实例、也不管理它），本机不再产出 MySQL 端点：
// 端点只登记「真正跑在这台机器上的东西」。
func (d *Driver) Endpoints(ctx stackkit.EndpointCtx) []stackkit.Endpoint {
	ip := ctx.Host.HostIP
	port := stackkit.PickParam(ctx.Params, "port", "8848")
	return []stackkit.Endpoint{{
		Name: "Nacos 控制台", Component: compNacos,
		URL: "http://" + ip + ":" + port + "/nacos/", Role: ctx.Host.Role,
	}}
}
