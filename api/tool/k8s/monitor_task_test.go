package k8s

import (
	"errors"
	"strings"
	"testing"
)

func TestMonitorInstallTaskLifecycle(t *testing.T) {
	const id int64 = 9001
	defer func() {
		monitorInstallTasks.mu.Lock()
		delete(monitorInstallTasks.tasks, id)
		monitorInstallTasks.mu.Unlock()
	}()
	steps := []monitorInstallStep{
		{Key: "prepare", Label: "校验配置与集群连接"},
		{Key: "apply", Label: "部署监控组件"},
	}
	if err := monitorInstallTasks.begin(id, steps); err != nil {
		t.Fatal(err)
	}
	initial := monitorInstallTasks.view(id)
	initialSteps := initial["steps"].([]object)
	if len(initialSteps) != 2 || initialSteps[0]["status"] != "running" || initialSteps[1]["status"] != "pending" {
		t.Fatalf("unexpected initial steps: %v", initialSteps)
	}
	if err := monitorInstallTasks.begin(id, steps); err == nil || !strings.Contains(err.Error(), "后台执行") {
		t.Fatalf("duplicate task should be rejected: %v", err)
	}
	wake, unwatch := monitorInstallTasks.watch(id)
	defer unwatch()
	monitorInstallTasks.update(id, "apply", "正在部署监控组件…")
	select {
	case <-wake:
	default:
		t.Fatal("watcher was not notified on progress update")
	}
	view := monitorInstallTasks.view(id)
	if view["status"] != "running" || view["phase"] != "apply" || view["message"] != "正在部署监控组件…" {
		t.Fatalf("unexpected running view: %v", view)
	}
	runningSteps := view["steps"].([]object)
	if runningSteps[0]["status"] != "done" || runningSteps[1]["status"] != "running" {
		t.Fatalf("unexpected running steps: %v", runningSteps)
	}
	monitorInstallTasks.finish(id, []string{"创建 Namespace/infra-ops-addons"}, nil)
	view = monitorInstallTasks.view(id)
	if view["status"] != "succeeded" || view["finishedAt"].(int64) == 0 || len(view["plan"].([]string)) != 1 {
		t.Fatalf("unexpected succeeded view: %v", view)
	}
	if steps := view["steps"].([]object); steps[0]["status"] != "done" || steps[1]["status"] != "done" {
		t.Fatalf("unexpected succeeded steps: %v", steps)
	}
	if err := monitorInstallTasks.begin(id, steps); err != nil {
		t.Fatalf("finished task should allow retry: %v", err)
	}
	monitorInstallTasks.update(id, "apply", "正在部署监控组件…")
	monitorInstallTasks.finish(id, nil, errors.New("部署失败"))
	view = monitorInstallTasks.view(id)
	if view["status"] != "failed" || view["error"] != "部署失败" {
		t.Fatalf("unexpected failed view: %v", view)
	}
	if failedSteps := view["steps"].([]object); failedSteps[0]["status"] != "done" || failedSteps[1]["status"] != "failed" {
		t.Fatalf("unexpected failed steps: %v", failedSteps)
	}
	if monitorInstallTasks.view(999999) != nil {
		t.Fatal("unknown cluster should have no task")
	}
}
