// cluster_test.go 自动识别 k8s 节点角色/集群归属的确定性判定。
package hostsec

import (
	"strings"
	"testing"
)

const testCA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// TestDetectClusterControlPlane 控制面：apiserver 进程 + 静态 Pod 清单 + 6443 + kubelet → high，CA 归组。
func TestDetectClusterControlPlane(t *testing.T) {
	sec := sections{
		"PROC": ` 1000 1 root Ss 900 kube-apiserver /usr/local/bin/kube-apiserver --advertise-address=10.0.0.10
 1001 1 root Ss 900 kube-controller /usr/local/bin/kube-controller-manager
 1002 1 root Ss 900 kube-scheduler /usr/local/bin/kube-scheduler
 1100 1 root Ss 900 kubelet /usr/bin/kubelet --config=/var/lib/kubelet/config.yaml
`,
		"K8S": `hostname: master-01
unit: kubelet active=active enabled=enabled
manifest: kube-apiserver.yaml
manifest: kube-controller-manager.yaml
manifest: kube-scheduler.yaml
manifest: etcd.yaml
kubeconfig: /etc/kubernetes/kubelet.conf server=https://10.0.0.10:6443 name=kubernetes
ca: /etc/kubernetes/pki/ca.crt ` + testCA + `
runtime: containerd active=active
cni: calico.conflist
`,
		"NET": "tcp LISTEN 0 4096 0.0.0.0:6443 0.0.0.0:* users:((\"kube-apiserver\",pid=1000))\n" +
			"tcp LISTEN 0 4096 0.0.0.0:10250 0.0.0.0:* users:((\"kubelet\",pid=1100))\n",
	}
	ci := detectCluster(sec)
	if ci.Role != "control-plane" || ci.Confidence != "high" {
		t.Fatalf("应识别为控制面 high: %+v", ci)
	}
	if ci.Cluster != "ca:0123456789ab" {
		t.Fatalf("集群归属应优先用 CA 哈希: %s", ci.Cluster)
	}
	joined := strings.Join(ci.Evidence, "\n")
	for _, want := range []string{"proc kube-apiserver", "manifest kube-apiserver.yaml", "port 6443", "unit kubelet"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("证据缺少 %q:\n%s", want, joined)
		}
	}
	if f := clusterFindings(sec); len(f) != 1 || f[0].Level != "info" || !strings.Contains(f[0].Title, "控制面") {
		t.Fatalf("应输出角色 info 发现项: %+v", f)
	}
}

// TestDetectClusterWorker 工作节点：kubelet + 10250，无控制面信号。
func TestDetectClusterWorker(t *testing.T) {
	sec := sections{
		"PROC": ` 2100 1 root Ss 900 kubelet /usr/bin/kubelet --config=/var/lib/kubelet/config.yaml`,
		"K8S": `hostname: node-01
unit: kubelet active=active enabled=enabled
unit: kube-proxy active=active enabled=enabled
kubeconfig: /etc/kubernetes/kubelet.conf server=https://10.0.0.10:6443 name=kubernetes
ca: /etc/kubernetes/pki/ca.crt ` + testCA + `
runtime: containerd active=active
`,
		"NET": "tcp LISTEN 0 4096 0.0.0.0:10250 0.0.0.0:* users:((\"kubelet\",pid=2100))\n",
	}
	ci := detectCluster(sec)
	if ci.Role != "worker" || ci.Confidence != "high" {
		t.Fatalf("应识别为工作节点 high: %+v", ci)
	}
	if ci.Cluster != "ca:0123456789ab" {
		t.Fatalf("集群归属不对: %s", ci.Cluster)
	}
}

// TestDetectClusterPortOnly 端口单独出现不下结论：6443/10250 可能是别的服务。
func TestDetectClusterPortOnly(t *testing.T) {
	sec := sections{"NET": "tcp LISTEN 0 4096 0.0.0.0:6443 0.0.0.0:*\ntcp LISTEN 0 4096 0.0.0.0:10250 0.0.0.0:*\n"}
	ci := detectCluster(sec)
	if ci.Role != "non-k8s" {
		t.Fatalf("只有端口不应判 k8s 角色: %+v", ci)
	}
	if f := clusterFindings(sec); f != nil {
		t.Fatalf("非 k8s 主机不应产生角色发现项: %+v", f)
	}
}

// TestDetectClusterK3sAgent k3s agent：进程 comm=k3s + args agent + --server，端点作为集群归属。
func TestDetectClusterK3sAgent(t *testing.T) {
	sec := sections{
		"PROC": ` 2400 1 root Ss 900 k3s /usr/local/bin/k3s agent --server https://10.0.0.10:6443`,
		"K8S":  "hostname: k3s-node-01\n",
	}
	ci := detectCluster(sec)
	if ci.Role != "worker" {
		t.Fatalf("k3s agent 应判工作节点: %+v", ci)
	}
	if ci.Cluster != "endpoint:10.0.0.10:6443" {
		t.Fatalf("k3s agent 集群端点不对: %s", ci.Cluster)
	}
}

// TestDetectClusterInstalledOnly 只装包未启动：不能算 worker，避免把废弃节点当在线节点。
func TestDetectClusterInstalledOnly(t *testing.T) {
	sec := sections{
		"K8S": `unit: kubelet active=inactive enabled=enabled
bin: kubelet /usr/bin/kubelet
`,
	}
	ci := detectCluster(sec)
	if ci.Role != "k8s-installed" || ci.Confidence != "low" {
		t.Fatalf("应判 k8s-installed low: %+v", ci)
	}
}

// TestDetectClusterManaged 托管集群：没有本地 ca.crt，用 kubelet.conf 的 CA data 前缀归组。
func TestDetectClusterManaged(t *testing.T) {
	sec := sections{
		"PROC": ` 3000 1 root Ss 900 kubelet /usr/bin/kubelet --config=/var/lib/kubelet/config.yaml`,
		"K8S": `unit: kubelet active=active enabled=enabled
kubeconfig: /etc/kubernetes/kubelet.conf server=https://api.example.com:6443 name=kubernetes ca=LS0tLS1CRUdJTiQ0VkVSVElGSUNBVEUtLS0tLQ
`,
	}
	ci := detectCluster(sec)
	if ci.Role != "worker" {
		t.Fatalf("托管节点应判 worker: %+v", ci)
	}
	if !strings.HasPrefix(ci.Cluster, "ca-data:LS0tLS1CRUdJTi") {
		t.Fatalf("托管集群应优先用 CA data 归组: %s", ci.Cluster)
	}
}

// TestAggregateGroups 按集群+角色分组：控制面的 6443 不能出现在工作节点的差异里。
func TestAggregateGroups(t *testing.T) {
	cp := func(name string) fusionHost {
		return fusionHost{Name: name, Cluster: "ca:x", Role: "control-plane", Findings: []Finding{
			{Module: "网络", Level: "warn", Title: "监听 6443（kube-apiserver）"},
			{Module: "审计设施", Level: "warn", Title: "auditd 未运行"},
		}}
	}
	wk := func(name string, extra ...Finding) fusionHost {
		fs := append([]Finding{{Module: "审计设施", Level: "warn", Title: "auditd 未运行"}}, extra...)
		return fusionHost{Name: name, Cluster: "ca:x", Role: "worker", Findings: fs}
	}
	hosts := []fusionHost{
		cp("master-01"), cp("master-02"), cp("master-03"),
		wk("node-01"), wk("node-02"),
		wk("node-03", Finding{Module: "SSH", Level: "warn", Title: "某节点独有配置"}),
	}
	groups := aggregateGroups(hosts)
	if len(groups) != 2 {
		t.Fatalf("应分 2 组，实际 %d: %+v", len(groups), groups)
	}
	var cpGroup, wkGroup *groupAgg
	for i := range groups {
		if strings.Contains(groups[i].Label, "控制面") {
			cpGroup = &groups[i]
		}
		if strings.Contains(groups[i].Label, "工作节点") {
			wkGroup = &groups[i]
		}
	}
	if cpGroup == nil || wkGroup == nil {
		t.Fatalf("分组标签不对: %+v", groups)
	}
	// 控制面组内 6443 是基线（3/3），不应算差异
	for _, it := range cpGroup.Rare {
		if strings.Contains(it.Title, "6443") {
			t.Fatalf("控制面的 6443 不应算组内差异: %+v", cpGroup.Rare)
		}
	}
	// 工作节点组内的独有项才该进差异
	found := false
	for _, it := range wkGroup.Rare {
		if strings.Contains(it.Title, "某节点独有") {
			found = true
		}
		if strings.Contains(it.Title, "6443") {
			t.Fatalf("工作节点组不该出现控制面的 6443: %+v", wkGroup.Rare)
		}
	}
	if !found {
		t.Fatalf("工作节点组应保留独有异常: %+v", wkGroup.Rare)
	}
}
