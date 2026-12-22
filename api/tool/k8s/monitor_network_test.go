package k8s

import (
	"context"
	"strings"
	"testing"
)

func TestMonitorNetworkCiliumHubbleAndMesh(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"5.10.134-al8.x86_64"}}}]}`)
	pods := []byte(`{"items":[{"metadata":{"namespace":"default","name":"web-1","labels":{"security.istio.io/tlsMode":"istio"}},"spec":{"containers":[{"name":"app"},{"name":"istio-proxy"}]}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-system","name":"cilium","labels":{"k8s-app":"cilium"}},"spec":{"template":{"spec":{"containers":[{"name":"cilium-agent","image":"quay.io/cilium/cilium:v1.16.0"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		if ns == "kube-system" && name == "cilium-config" {
			return map[string]string{"enable-hubble": "true", "hubble-metrics": "dns,flow"}, nil
		}
		return nil, apiStatus(404)
	}
	report := monitorNetworkReport(context.Background(), read, nodes, pods, ds, "", "")
	if report["cni"] != "Cilium" || report["cniMode"] != "eBPF" || report["level"] != "full" || report["mode"] != "hubble" {
		t.Fatalf("report=%v", report)
	}
	if obj(report["ebpf"])["enabled"] != true || obj(report["hubble"])["enabled"] != true || obj(report["hubble"])["metrics"] != true {
		t.Fatalf("ebpf=%v hubble=%v", report["ebpf"], report["hubble"])
	}
	if mesh := report["serviceMesh"].([]string); len(mesh) != 1 || mesh[0] != "Istio" {
		t.Fatalf("mesh=%v", mesh)
	}
	if obj(report["kernel"])["ebpfCapable"] != true {
		t.Fatalf("kernel=%v", report["kernel"])
	}
}

func TestMonitorNetworkCiliumWithoutHubble(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"5.15.0"}}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-system","name":"cilium"},"spec":{"template":{"spec":{"containers":[{"name":"cilium-agent","image":"cilium/cilium:v1.15"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		return map[string]string{"enable-hubble": "false"}, nil
	}
	report := monitorNetworkReport(context.Background(), read, nodes, nil, ds, "", "")
	if report["cni"] != "Cilium" || obj(report["ebpf"])["enabled"] != true || obj(report["hubble"])["enabled"] != false || report["level"] != "partial" {
		t.Fatalf("report=%v", report)
	}
}

func TestMonitorNetworkCalicoEBPF(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"4.19.90"}}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"calico-system","name":"calico-node"},"spec":{"template":{"spec":{"containers":[{"name":"calico-node","image":"docker.io/calico/node:v3.27.0","env":[{"name":"FELIX_BPFENABLED","value":"true"}]}]}}}}]}`)
	report := monitorNetworkReport(context.Background(), nil, nodes, nil, ds, "", "")
	if report["cni"] != "Calico" || report["cniMode"] != "eBPF" || obj(report["ebpf"])["enabled"] != true || report["level"] != "partial" || report["mode"] != "ebpf" {
		t.Fatalf("report=%v", report)
	}
	if !strings.Contains(str(obj(report["ebpf"])["detail"]), "FELIX_BPFENABLED=true") {
		t.Fatalf("ebpf=%v", report["ebpf"])
	}
}

func TestMonitorNetworkFlannelAndKernelFallback(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"4.14.0"}}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-flannel","name":"kube-flannel-ds"},"spec":{"template":{"spec":{"containers":[{"name":"kube-flannel","image":"docker.io/flannel/flannel:v0.24.0"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		if name == "kube-flannel-cfg" {
			return map[string]string{"net-conf.json": `{"Backend":{"Type":"VXLAN"}}`}, nil
		}
		return nil, apiStatus(404)
	}
	report := monitorNetworkReport(context.Background(), read, nodes, nil, ds, "", "")
	if report["cni"] != "Flannel" || report["cniMode"] != "vxlan" || obj(report["ebpf"])["enabled"] != false || report["level"] != "basic" {
		t.Fatalf("report=%v", report)
	}
	if obj(report["kernel"])["ebpfCapable"] != false {
		t.Fatalf("kernel=%v", report["kernel"])
	}
}

func TestMonitorNetworkTerwayDataPathV2(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"6.6.102-8.0.2.alnx4.x86_64"}}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-system","name":"terway-eniip"},"spec":{"template":{"spec":{"containers":[{"name":"terway","image":"registry.aliyuncs.com/acs/terway:v1.16.4"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		if ns == "kube-system" && name == "eni-config" {
			return map[string]string{
				"10-terway.conf":         `{"cniVersion":"0.4.0","name":"terway","eniip_virtual_type":"datapathv2","cilium_args":"--prometheus-serve-addr=:9962"}`,
				"disable_network_policy": "false",
				"eni_conf":               `{"max_pool_size":5}`,
			}, nil
		}
		return nil, apiStatus(404)
	}
	report := monitorNetworkReport(context.Background(), read, nodes, nil, ds, "", "")
	if report["cni"] != "Terway" || report["cniMode"] != "共享 ENI · DataPath V2" || obj(report["ebpf"])["enabled"] != true || report["level"] != "partial" || report["mode"] != "ebpf" {
		t.Fatalf("report=%v", report)
	}
	terway := obj(report["terway"])
	if terway["eniMode"] != "shared" || terway["eniModeLabel"] != "共享 ENI" || terway["version"] != "v1.16.4" || terway["acceleration"] != "DataPath V2" {
		t.Fatalf("terway=%v", terway)
	}
	np := obj(terway["networkPolicy"])
	if np["enabled"] != true || np["mode"] != "eBPF" {
		t.Fatalf("networkPolicy=%v", np)
	}
	metrics := obj(terway["metrics"])
	if metrics["applicable"] != true || metrics["enabled"] != true || metrics["endpoint"] != ":9962" {
		t.Fatalf("metrics=%v", metrics)
	}
	if obj(report["kernel"])["datapathV2Capable"] != true || networkWarnings(report) != "" {
		t.Fatalf("kernel=%v warnings=%v", report["kernel"], report["warnings"])
	}
	hubble := obj(report["hubble"])
	if hubble["applicable"] != false || hubble["enabled"] != false || !strings.Contains(str(hubble["detail"]), "Terway") {
		t.Fatalf("hubble=%v", hubble)
	}
}

func TestMonitorNetworkTerwaySharedVeth(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"5.15.0"}}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-system","name":"terway-eniip"},"spec":{"template":{"spec":{"containers":[{"name":"terway","image":"registry.aliyuncs.com/acs/terway:v1.16.4"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		if ns == "kube-system" && name == "eni-config" {
			return map[string]string{
				"10-terway.conf":         `{"eniip_virtual_type":"veth","cilium_args":""}`,
				"disable_network_policy": "true",
			}, nil
		}
		return nil, apiStatus(404)
	}
	report := monitorNetworkReport(context.Background(), read, nodes, nil, ds, "", "")
	if report["cni"] != "Terway" || report["cniMode"] != "共享 ENI" || obj(report["ebpf"])["enabled"] != false || report["level"] != "basic" || report["mode"] != "metrics" {
		t.Fatalf("report=%v", report)
	}
	terway := obj(report["terway"])
	if terway["eniMode"] != "shared" || terway["acceleration"] != "常规 ENI（veth）" {
		t.Fatalf("terway=%v", terway)
	}
	np := obj(terway["networkPolicy"])
	if np["enabled"] != false || np["mode"] != "disabled" {
		t.Fatalf("networkPolicy=%v", np)
	}
	if obj(terway["metrics"])["applicable"] != false {
		t.Fatalf("metrics=%v", terway["metrics"])
	}
}

func TestMonitorNetworkTerwayExclusive(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux","k8s.aliyun.com/exclusive-mode-eni-type":"eniOnly"}},"status":{"allocatable":{"aliyun/eni":"7"},"nodeInfo":{"kernelVersion":"5.10.134-al8.x86_64"}}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-system","name":"terway-eni"},"spec":{"template":{"spec":{"containers":[{"name":"terway","image":"registry.aliyuncs.com/acs/terway:v1.11.0"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		if ns == "kube-system" && name == "eni-config" {
			return map[string]string{
				"10-terway.conf":         `{"eniip_virtual_type":"datapathv2"}`,
				"disable_network_policy": "false",
			}, nil
		}
		return nil, apiStatus(404)
	}
	report := monitorNetworkReport(context.Background(), read, nodes, nil, ds, "", "")
	if report["cni"] != "Terway" || report["cniMode"] != "独占 ENI" || obj(report["ebpf"])["enabled"] != false || report["level"] != "basic" || report["mode"] != "metrics" {
		t.Fatalf("report=%v", report)
	}
	if !strings.Contains(str(obj(report["ebpf"])["detail"]), "独占 ENI") {
		t.Fatalf("ebpf=%v", report["ebpf"])
	}
	terway := obj(report["terway"])
	if terway["eniMode"] != "exclusive" || terway["acceleration"] != "不支持（独占 ENI）" {
		t.Fatalf("terway=%v", terway)
	}
	np := obj(terway["networkPolicy"])
	if np["enabled"] != false || np["mode"] != "unsupported" {
		t.Fatalf("networkPolicy=%v", np)
	}
}

func TestMonitorNetworkTerwayMixed(t *testing.T) {
	nodes := []byte(`{"items":[
		{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"6.6.102-8.0.2.alnx4.x86_64"}}},
		{"metadata":{"labels":{"kubernetes.io/os":"linux","k8s.aliyun.com/exclusive-mode-eni-type":"eniOnly"}},"status":{"allocatable":{"aliyun/eni":"7"},"nodeInfo":{"kernelVersion":"6.6.102-8.0.2.alnx4.x86_64"}}}
	]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-system","name":"terway-eniip"},"spec":{"template":{"spec":{"containers":[{"name":"terway","image":"registry.aliyuncs.com/acs/terway:v1.16.4"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		if ns == "kube-system" && name == "eni-config" {
			return map[string]string{
				"10-terway.conf":         `{"eniip_virtual_type":"datapathv2","cilium_args":""}`,
				"disable_network_policy": "false",
			}, nil
		}
		return nil, apiStatus(404)
	}
	report := monitorNetworkReport(context.Background(), read, nodes, nil, ds, "", "")
	if report["cni"] != "Terway" || report["cniMode"] != "共享 ENI + 独占 ENI" || obj(report["ebpf"])["enabled"] != true || report["level"] != "partial" || report["mode"] != "ebpf" {
		t.Fatalf("report=%v", report)
	}
	terway := obj(report["terway"])
	if terway["eniMode"] != "mixed" || terway["acceleration"] != "DataPath V2（仅共享 ENI 节点）" {
		t.Fatalf("terway=%v", terway)
	}
	if !strings.Contains(str(obj(report["ebpf"])["detail"]), "独占 ENI 节点不支持") {
		t.Fatalf("ebpf=%v", report["ebpf"])
	}
	np := obj(terway["networkPolicy"])
	if np["enabled"] != true || np["mode"] != "eBPF" || !strings.Contains(str(np["detail"]), "仅共享 ENI 节点生效") {
		t.Fatalf("networkPolicy=%v", np)
	}
}

func TestMonitorNetworkTerwayIPvlanLegacy(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"4.19.90"}}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-system","name":"terway-eniip"},"spec":{"template":{"spec":{"containers":[{"name":"terway","image":"registry.aliyuncs.com/acs/terway:v1.7.0"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		if ns == "kube-system" && name == "eni-config" {
			return map[string]string{
				"10-terway.conf":         `{"eniip_virtual_type":"ipvlan","cilium_args":""}`,
				"disable_network_policy": "false",
			}, nil
		}
		return nil, apiStatus(404)
	}
	report := monitorNetworkReport(context.Background(), read, nodes, nil, ds, "", "")
	if report["cni"] != "Terway" || report["cniMode"] != "共享 ENI · IPvlan + eBPF" || obj(report["ebpf"])["enabled"] != true || report["level"] != "partial" || report["mode"] != "ebpf" {
		t.Fatalf("report=%v", report)
	}
	if obj(report["kernel"])["ebpfCapable"] != true || obj(report["kernel"])["datapathV2Capable"] != false {
		t.Fatalf("kernel=%v", report["kernel"])
	}
	terway := obj(report["terway"])
	if terway["acceleration"] != "IPvlan + eBPF（旧版）" {
		t.Fatalf("terway=%v", terway)
	}
	np := obj(terway["networkPolicy"])
	if np["enabled"] != true || np["mode"] != "iptables" {
		t.Fatalf("networkPolicy=%v", np)
	}
}

func TestMonitorNetworkTerwayDataPathV2KernelWarning(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"5.4.0"}}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-system","name":"terway-eniip"},"spec":{"template":{"spec":{"containers":[{"name":"terway","image":"registry.aliyuncs.com/acs/terway:v1.16.4"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		return map[string]string{
			"10-terway.conf":         `{"eniip_virtual_type":"datapathv2"}`,
			"disable_network_policy": "false",
		}, nil
	}
	report := monitorNetworkReport(context.Background(), read, nodes, nil, ds, "", "")
	if obj(report["ebpf"])["enabled"] != true || obj(report["kernel"])["datapathV2Capable"] != false {
		t.Fatalf("report=%v", report)
	}
	if !strings.Contains(networkWarnings(report), "5.10") {
		t.Fatalf("warnings=%v", report["warnings"])
	}
}

func TestMonitorNetworkTerwayDefaults(t *testing.T) {
	nodes := []byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/os":"linux"}},"status":{"nodeInfo":{"kernelVersion":"6.6.102-8.0.2.alnx4.x86_64"}}}]}`)
	ds := []byte(`{"items":[{"metadata":{"namespace":"kube-system","name":"terway-eniip","labels":{"app":"terway"}},"spec":{"template":{"spec":{"containers":[{"name":"terway","image":"registry.aliyuncs.com/acs/terway:v1.8.0"}]}}}}]}`)
	read := func(ctx context.Context, ns, name string) (map[string]string, error) {
		if ns == "kube-system" && name == "eni-config" {
			return map[string]string{"eni_conf": `{"max_pool_size":5,"enable_network_policy":true}`}, nil
		}
		return nil, apiStatus(404)
	}
	report := monitorNetworkReport(context.Background(), read, nodes, nil, ds, "", "")
	hubble := obj(report["hubble"])
	terway := obj(report["terway"])
	if report["cni"] != "Terway" || report["cniMode"] != "共享 ENI" || obj(report["ebpf"])["enabled"] != nil {
		t.Fatalf("report=%v", report)
	}
	if terway["eniMode"] != "shared" || terway["acceleration"] != "无法确认" {
		t.Fatalf("terway=%v", terway)
	}
	if hubble["applicable"] != false || hubble["enabled"] != false || !strings.Contains(str(hubble["detail"]), "Terway") {
		t.Fatalf("hubble=%v", hubble)
	}
	if report["level"] != "basic" || report["mode"] != "metrics" || report["topologyLabel"] != "需确认 Terway 数据面" {
		t.Fatalf("report=%v", report)
	}
}

func networkWarnings(report object) string {
	warnings, _ := report["warnings"].([]string)
	return strings.Join(warnings, "；")
}

func TestMonitorNetworkUnknown(t *testing.T) {
	report := monitorNetworkReport(context.Background(), nil, nil, nil, nil, "", "")
	if report["cni"] != "未识别" || report["level"] != "unknown" || report["mode"] != "unknown" {
		t.Fatalf("report=%v", report)
	}
	if obj(report["hubble"])["applicable"] != false || obj(report["ebpf"])["enabled"] != false {
		t.Fatalf("report=%v", report)
	}
}
