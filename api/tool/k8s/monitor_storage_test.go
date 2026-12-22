package k8s

import (
	"context"
	"strings"
	"testing"
)

func TestStorageProvisioner(t *testing.T) {
	for _, kind := range []string{"nfs", "nas"} {
		t.Run(kind, func(t *testing.T) {
			mock := newMonitorMock()
			v, server := monitorConn(t, mock)
			defer server.Close()
			ctx := context.Background()
			in := monitorSCInput{Name: "statefu-nfs", Type: kind, Address: "nfs.example.com/data/storageclass", Preview: true}
			report, err := v.provisionMonitorSC(ctx, in)
			if err != nil || len(mock.objects) != 0 {
				t.Fatal(report, err)
			}
			if report["address"] != "nfs.example.com:/data/storageclass" {
				t.Fatal(report)
			}
			ns := str(report["namespace"])
			mock.failOnce = true
			in.Preview = false
			if _, err = v.provisionMonitorSC(ctx, in); err == nil || len(mock.objects) != 6 {
				t.Fatal("expected interruption before deployment", err, len(mock.objects))
			}
			if _, err = v.provisionMonitorSC(ctx, in); err != nil || len(mock.objects) != 8 {
				t.Fatal("resume", err)
			}
			for _, binding := range mock.objects {
				if ref := obj(binding["roleRef"]); ref != nil && ref["apiGroup"] != "rbac.authorization.k8s.io" {
					t.Fatal(ref)
				}
			}
			sc := mock.objects[clusterPaths["storageclasses"]+"/"+in.Name]
			deploy := mock.objects["/apis/apps/v1/namespaces/"+ns+"/deployments/"+ns]
			pod := obj(obj(obj(deploy["spec"])["template"])["spec"])
			env := arr(monitorContainer(monitorResource{body: deploy})["env"])
			vol := obj(obj(arr(pod["volumes"])[0])["nfs"])
			if sc["provisioner"] != obj(env[0])["value"] || vol["server"] != "nfs.example.com" || vol["path"] != "/data/storageclass" || obj(sc["metadata"])["namespace"] != nil || obj(obj(sc["metadata"])["annotations"])["storageclass.kubernetes.io/is-default-class"] != nil {
				t.Fatal(sc, deploy)
			}
			if _, err = v.provisionMonitorSC(ctx, in); err == nil {
				t.Fatal("must not overwrite")
			}
		})
	}
}

func TestCephSC(t *testing.T) {
	in := monitorSCInput{Name: "ceph-data", Type: "ceph", Address: "rook-ceph/replicapool"}
	plan, err := monitorSCPlan(in)
	if err != nil || len(plan) != 1 || plan[0].body["provisioner"] != "rook-ceph.rbd.csi.ceph.com" || obj(plan[0].body["parameters"])["pool"] != "replicapool" {
		t.Fatal(plan, err)
	}
	for _, addr := range []string{"bad", "foo:/../dir", "http://example.com", "nfs:/a/../b", "nfs:relative"} {
		if _, err := monitorSCPlan(monitorSCInput{Name: "test", Type: "nfs", Address: addr}); err == nil {
			t.Fatal(addr)
		}
	}
}

func TestMonitorStorageAndLimits(t *testing.T) {
	for _, maxGi := range []int{0, 100} {
		workloads, roles := 0, 0
		for _, r := range monitorResourcesWithExpansion("sc", "test", maxGi) {
			if c := monitorContainer(r); c != nil {
				workloads++
				limits := obj(obj(c["resources"])["limits"])
				if str(limits["cpu"]) == "" || str(limits["memory"]) == "" {
					t.Fatal(c["name"])
				}
			}
			if r.body["kind"] == "Role" {
				roles++
				rules := r.body["rules"].([]object)
				if maxGi == 0 && len(rules) != 0 {
					t.Fatal("unexpected access")
				}
				if maxGi > 0 {
					names := rules[0]["resourceNames"].([]string)
					if len(rules) != 1 || len(names) != 1 || names[0] != "vm-data" {
						t.Fatal(rules)
					}
				}
			}
		}
		if workloads != 8 || roles != 1 {
			t.Fatal(workloads, roles)
		}
	}
}

func TestStorageImageMigration(t *testing.T) {
	fetch := func(context.Context, string, string) ([]string, error) { return nil, nil }
	const registry = "registry.example.com/infra-ops"
	res, err := buildMonitorImageMigration(context.Background(), registry, fetch, true)
	if err != nil {
		t.Fatal(err)
	}
	expected := registry + "/nfs-subdir-external-provisioner:v4.0.2"
	if !strings.Contains(str(res["prompt"]), scImage) || !strings.Contains(str(res["configJSON"]), expected) {
		t.Fatal("missing NFS migration")
	}
	plan, err := buildMigrationAIPlan(res, []string{scComponent})
	if err != nil || len(plan.Items) != 1 || plan.Items[0].Source != scImage || plan.Items[0].Target != expected {
		t.Fatal(err, plan.Items)
	}
	mock := newMonitorMock()
	v, srv := monitorConn(t, mock)
	defer srv.Close()
	cfg := monitorSCInput{Name: "test", Type: "nas", Address: "nfs.example.com", MountPath: "/data", Image: expected, Preview: true, pull: &monitorApplyOptions{PullSecretName: "registry", RegistryServer: "registry.example.com", RegistryUsername: "robot", RegistryPassword: "demo"}}
	report, err := v.provisionMonitorSC(context.Background(), cfg)
	if err != nil || len(mock.objects) != 0 || report["address"] != "nfs.example.com:/data" || report["image"] != expected {
		t.Fatal(report, err)
	}
	cfg.Preview = false
	if _, err = v.provisionMonitorSC(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	ns := str(report["namespace"])
	dep := mock.objects["/apis/apps/v1/namespaces/"+ns+"/deployments/"+ns]
	pod := obj(obj(obj(dep["spec"])["template"])["spec"])
	if mock.objects["/api/v1/namespaces/"+ns+"/secrets/registry"] == nil || len(arr(pod["imagePullSecrets"])) != 1 || obj(arr(pod["containers"])[0])["image"] != expected {
		t.Fatal("private deployment incorrect")
	}
	cfg.Address = "server:/dir"
	if _, err = monitorSCPlan(cfg); err == nil {
		t.Fatal("unexpected combined address")
	}
}
