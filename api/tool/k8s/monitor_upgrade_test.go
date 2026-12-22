package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

const upgradeDeployments = "/apis/apps/v1/namespaces/" + monitorNS + "/deployments/"

func setupConfigUpgrade(t *testing.T) (connection, *monitorMock) {
	t.Helper()
	mock := newMonitorMock()
	v, srv := monitorConn(t, mock)
	t.Cleanup(srv.Close)
	if _, err := v.applyMonitor(context.Background(), "ssd", false); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	deploy := mock.objects[upgradeDeployments+"notify-adapter"]
	obj(deploy["metadata"])["generation"] = 2
	deploy["status"] = object{"observedGeneration": 2, "replicas": 1, "updatedReplicas": 1, "readyReplicas": 1, "availableReplicas": 1}
	mock.notify = fmt.Sprintf(`{"feishuCardVersion":%d,"items":[]}`, feishuCardVersion)
	mock.mu.Unlock()
	return v, mock
}

func TestUpgradeConfigOnly(t *testing.T) {
	v, mock := setupConfigUpgrade(t)
	ctx := context.Background()
	rows, patches, err := v.configChanges(ctx, nil)
	if err != nil || len(rows) != 4 || len(patches) != 0 {
		t.Fatal(rows, patches, err)
	}
	for _, r := range rows {
		if r["note"] != nil {
			t.Fatal(r)
		}
	}
	cmPath := "/api/v1/namespaces/" + monitorNS + "/configmaps/notify-adapter-script"
	depPath := upgradeDeployments + "notify-adapter"
	mock.mu.Lock()
	obj(mock.objects[cmPath]["data"])["adapter.py"] = "old"
	mock.mu.Unlock()
	rows, patches, err = v.configChanges(ctx, []string{"notify-adapter"})
	if err != nil || len(patches) != 2 || patches[0].Path != cmPath || patches[1].Path != depPath {
		t.Fatal(err, rows, patches)
	}
	if obj(patches[0].Body["data"])["adapter.py"] != notifyAdapterScript || len(obj(patches[0].Body["data"])) != 1 {
		t.Fatal("unexpected script")
	}
	template := obj(obj(patches[1].Body["spec"])["template"])
	if len(template) != 1 || template["metadata"] == nil || template["spec"] != nil {
		t.Fatal("Pod spec overwritten", template)
	}
	if err := v.patchUpgrade(ctx, patches, true); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	if obj(mock.objects[cmPath]["data"])["adapter.py"] != "old" {
		t.Error("dry run wrote config")
	}
	obj(mock.objects[cmPath]["metadata"])["resourceVersion"] = "43"
	mock.mu.Unlock()
	if err := v.patchUpgrade(ctx, patches, false); err == nil {
		t.Fatal("stale version accepted")
	}
	mock.mu.Lock()
	mock.objects[cmPath]["data"] = patches[0].Body["data"]
	obj(mock.objects[cmPath]["metadata"])["annotations"] = obj(patches[0].Body["metadata"])["annotations"]
	mock.mu.Unlock()
	_, pending, err := v.configChanges(ctx, []string{"notify-adapter"})
	if err != nil || len(pending) != 1 || pending[0].Path != depPath {
		t.Fatal("did not retry failed rollout", pending, err)
	}
	mock.mu.Lock()
	obj(obj(obj(mock.objects[depPath]["spec"])["template"])["metadata"])["annotations"] = obj(obj(obj(pending[0].Body["spec"])["template"])["metadata"])["annotations"]
	mock.mu.Unlock()
	_, pending, err = v.configChanges(ctx, []string{"notify-adapter"})
	if err != nil || len(pending) != 0 {
		t.Fatal("repeat upgrade", pending, err)
	}
	mock.mu.Lock()
	obj(obj(mock.objects[cmPath]["metadata"])["labels"])["app.kubernetes.io/managed-by"] = "other"
	mock.mu.Unlock()
	rows, patches, err = v.configChanges(ctx, []string{"notify-adapter"})
	if err != nil || len(patches) != 0 || rows[0]["note"] == nil {
		t.Fatal("unmanaged component", rows, err)
	}
}

func TestUpgradeMissingNotificationFingerprints(t *testing.T) {
	v, mock := setupConfigUpgrade(t)
	mock.mu.Lock()
	for _, file := range upgradeFiles {
		deploy := mock.objects[upgradeDeployments+file.component]
		delete(obj(obj(obj(deploy["spec"])["template"])["metadata"]), "annotations")
	}
	mock.mu.Unlock()

	rows, patches, err := v.configChanges(context.Background(), nil)
	if err != nil || len(patches) != 2 {
		t.Fatal(rows, patches, err)
	}
	want := map[string]object{
		upgradeDeployments + "notify-adapter": {"infra-ops.io/notify-script": revision([]byte(notifyAdapterScript))},
		upgradeDeployments + "alertmanager":   {"infra-ops.io/alertmanager-config": revision([]byte(alertmanagerConfig))},
	}
	for _, patch := range patches {
		annotations, ok := want[patch.Path]
		spec := object{"template": object{"metadata": object{"annotations": annotations}}}
		if !ok || mustJSON(patch.Body["spec"]) != mustJSON(spec) {
			t.Fatalf("unexpected legacy upgrade: %+v", patch)
		}
		delete(want, patch.Path)
	}
}

func TestUpgradeAdapterRuntime(t *testing.T) {
	v, mock := setupConfigUpgrade(t)
	ctx := context.Background()
	check := func() (object, []upgradePatch) {
		t.Helper()
		rows, patches, err := v.configChanges(ctx, []string{"notify-adapter"})
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		return rows[0], patches
	}
	const path = upgradeDeployments + "notify-adapter"
	for _, response := range []string{`{"items":[]}`, `{"feishuCardVersion":2,"items":[]}`} {
		mock.mu.Lock()
		mock.notify = response
		mock.mu.Unlock()
		row, patches := check()
		if len(patches) != 1 || patches[0].Path != path || row["changed"] != true || row["configChanged"] != false {
			t.Fatal("expected only a Deployment reload", row, patches)
		}
		spec := obj(patches[0].Body["spec"])
		template := obj(spec["template"])
		annotations := obj(obj(template["metadata"])["annotations"])
		if len(spec) != 1 || len(template) != 1 || str(annotations["infra-ops.io/notify-reload"]) == "" {
			t.Fatal("expected only Pod template annotations", patches)
		}
		if err := v.patchUpgrade(ctx, patches, true); err != nil {
			t.Fatal(err)
		}
		_, confirm := check()
		if revision(mustJSONBytes(patches)) != revision(mustJSONBytes(confirm)) {
			t.Fatal("preview and confirmation plans differ", patches, confirm)
		}
	}
	for _, response := range []string{`{}`, `null`, `bad response`} {
		mock.mu.Lock()
		mock.notify = response
		mock.mu.Unlock()
		if row, patches := check(); len(patches) != 0 || row["changed"] == true || row["note"] == nil {
			t.Fatal("invalid runtime response must not trigger a restart", row, patches)
		}
	}
	for _, field := range []string{"observedGeneration", "replicas", "updatedReplicas", "readyReplicas", "availableReplicas"} {
		mock.mu.Lock()
		mock.notify = `{"items":[]}`
		status := obj(mock.objects[path]["status"])
		previous := status[field]
		status[field] = 0
		mock.mu.Unlock()
		if row, patches := check(); len(patches) != 0 || row["changed"] == true || row["note"] == nil {
			t.Fatal("incomplete rollout triggered another restart", field, row, patches)
		}
		mock.mu.Lock()
		status[field] = previous
		mock.mu.Unlock()
	}
}

func TestUpgradeMigration(t *testing.T) {
	const base = "hub.local:5000/my/team/custom-single:"
	for _, tag := range []string{"v1.159.0", "v1.158.0", "v2.1.0", "latest", "v1.160.0-rc1"} {
		if item, _ := upgradeImage("vmsingle", base+"v1.159.0", tag); item != nil {
			t.Fatal("unexpected change", tag, item)
		}
	}
	if item, _ := upgradeImage("vmsingle", base+"v1.158.0@sha256:"+strings.Repeat("a", 64), "v1.159.0"); item != nil {
		t.Fatal("pinned image")
	}
	mock := newMonitorMock()
	v, srv := monitorConn(t, mock)
	defer srv.Close()
	ctx := context.Background()
	if _, err := v.applyMonitorImages(ctx, "ssd", false, map[string]string{"vmsingle": base + "v1.158.0"}); err != nil {
		t.Fatal(err)
	}
	raw, err := v.monitorImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := imageUpgrades(raw.([]object), []object{{"name": "vmsingle", "version": "v1.159.0", "resolved": true}, {"name": "vmagent", "version": "v1.160.0", "resolved": false}})
	for _, row := range rows {
		if row["name"] == "vmsingle" {
			if row["target"] != base+"v1.159.0" || row["private"] != true {
				t.Fatal(row)
			}
		} else if row["target"] != nil {
			t.Fatal(row)
		}
	}
	res, err := v.upgradeMigration(ctx, map[string]string{"vmsingle": base + "v1.159.0"})
	if err != nil {
		t.Fatal(err)
	}
	prompt := upgradePrompt(res["items"].([]object), str(res["configJSON"]))
	if !strings.Contains(prompt, base+"v1.159.0") || strings.Contains(prompt, "vmagent") || strings.Contains(prompt, "StorageClass") {
		t.Fatal("incremental prompt", prompt)
	}
	plan, err := buildMigrationAIPlan(res, []string{"vmsingle"})
	if err != nil || len(plan.Items) != 1 || plan.Items[0].Target != base+"v1.159.0" {
		t.Fatal(err, plan)
	}
	if _, err := v.upgradeMigration(ctx, map[string]string{"vmsingle": "other.local/custom-single:v1.159.0"}); err == nil {
		t.Fatal("repository change allowed")
	}
}
