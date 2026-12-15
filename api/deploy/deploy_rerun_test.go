package deploy

import (
	"encoding/json"
	"strings"
	"testing"

	"infra-ops/model"
	"infra-ops/store/repo"
)

// newRerunTestTemplate 一个带变量与两个可覆盖配置的模板。
func newRerunTestTemplate() *model.DeployTemplate {
	return &model.DeployTemplate{
		ID:   7,
		Name: "测试模板",
		Variables: json.RawMessage(`[
			{"name":"data_dir","label":"数据目录","default":"/data/app"},
			{"name":"port","label":"端口","default":"8080"}
		]`),
		Configs: json.RawMessage(`[
			{"key":"my_cnf","label":"MySQL 配置","file":"{{data_dir}}/my.cnf"},
			{"key":"nginx_conf","label":"Nginx 配置","file":"/etc/nginx/nginx.conf"}
		]`),
	}
}

func TestBuildRerunPlanSplitsParamsAndConfigs(t *testing.T) {
	tpl := newRerunTestTemplate()
	records := []repo.HostRecord{
		{
			RecID: 1,
			DeployTaskHost: model.DeployTaskHost{
				HostID: 11, HostName: "web-1", HostIP: "10.0.0.11", Status: "success",
				ParamsJSON: `{"data_dir":"/data/a","port":"9090","client_image":"mysql:8.0",` +
					`"__cfg.my_cnf":"[mysqld]\nbuffer=1G","__cfg.nginx_conf":"worker 4"}`,
			},
		},
		{
			RecID: 2,
			DeployTaskHost: model.DeployTaskHost{
				HostID: 12, HostName: "web-2", HostIP: "10.0.0.12", Status: "failed",
				ParamsJSON: `{"data_dir":"/data/b","port":"9090",` +
					`"__cfg.my_cnf":"[mysqld]\nbuffer=1G","__cfg.nginx_conf":"worker 8"}`,
			},
		},
	}

	plan := buildRerunPlan(&model.DeployTask{ID: 3, Status: "partial"}, records, tpl)

	if plan.TaskID != 3 || plan.TemplateID != 7 || plan.TemplateName != "测试模板" || plan.Status != "partial" {
		t.Fatalf("任务/模板元信息未回填: %+v", plan)
	}
	if len(plan.Hosts) != 2 {
		t.Fatalf("应回填 2 台主机，实际 %d", len(plan.Hosts))
	}
	if len(plan.FailedHostIDs) != 1 || plan.FailedHostIDs[0] != 12 {
		t.Fatalf("失败主机应只含 12，实际 %v", plan.FailedHostIDs)
	}

	// 变量只保留模板声明过的键：client_image 这类平台注入键与 __cfg.* 不能混进表单
	p := plan.Hosts[0].Params
	if p["data_dir"] != "/data/a" || p["port"] != "9090" {
		t.Fatalf("主机变量未按原值回填: %v", p)
	}
	if _, ok := p["client_image"]; ok {
		t.Fatalf("模板未声明的参数不应回填: %v", p)
	}
	for k := range p {
		if strings.HasPrefix(k, cfgParamPrefix) {
			t.Fatalf("__cfg.* 应归入配置而不是变量: %v", p)
		}
	}

	// 两台一致的 my_cnf 归到任务级；不一致的 nginx_conf 按主机级覆盖
	if plan.Configs["my_cnf"] != "[mysqld]\nbuffer=1G" {
		t.Fatalf("一致配置应归任务级: %v", plan.Configs)
	}
	if _, ok := plan.Configs["nginx_conf"]; ok {
		t.Fatalf("取值不一致的配置不能提到任务级: %v", plan.Configs)
	}
	if plan.HostConfigs["11"]["nginx_conf"] != "worker 4" || plan.HostConfigs["12"]["nginx_conf"] != "worker 8" {
		t.Fatalf("主机级配置未按原值回填: %v", plan.HostConfigs)
	}
}

func TestBuildRerunPlanTolerant(t *testing.T) {
	tpl := newRerunTestTemplate()

	// 无主机记录：返回空集合而不是 nil/panic
	plan := buildRerunPlan(&model.DeployTask{ID: 1, Status: "failed"}, nil, tpl)
	if plan.Hosts == nil || plan.Configs == nil || plan.HostConfigs == nil || plan.FailedHostIDs == nil {
		t.Fatalf("空任务也应返回可 JSON 序列化的空集合: %+v", plan)
	}
	if len(plan.Hosts) != 0 || len(plan.FailedHostIDs) != 0 {
		t.Fatalf("空任务不应编造主机: %+v", plan)
	}

	// 脏 params_json：按空参数处理，主机仍要出现在回填列表里
	plan = buildRerunPlan(&model.DeployTask{ID: 2, Status: "failed"}, []repo.HostRecord{{
		DeployTaskHost: model.DeployTaskHost{HostID: 21, HostName: "h", Status: "failed", ParamsJSON: "{bad json"},
	}}, tpl)
	if len(plan.Hosts) != 1 || plan.Hosts[0].HostID != 21 {
		t.Fatalf("脏参数不应丢掉主机: %+v", plan.Hosts)
	}
	if len(plan.Hosts[0].Params) != 0 {
		t.Fatalf("脏参数应按空处理: %v", plan.Hosts[0].Params)
	}
}

func TestBuildRerunPlanSingleHostConfig(t *testing.T) {
	// 只有一台主机有配置值时：值直接归任务级，行为与原来一致
	tpl := newRerunTestTemplate()
	plan := buildRerunPlan(&model.DeployTask{ID: 1, Status: "failed"}, []repo.HostRecord{{
		DeployTaskHost: model.DeployTaskHost{
			HostID: 31, HostName: "h", Status: "failed",
			ParamsJSON: `{"__cfg.my_cnf":"[mysqld]\nport=3307"}`,
		},
	}}, tpl)
	if plan.Configs["my_cnf"] != "[mysqld]\nport=3307" {
		t.Fatalf("单机配置应回填: %v", plan.Configs)
	}
}
