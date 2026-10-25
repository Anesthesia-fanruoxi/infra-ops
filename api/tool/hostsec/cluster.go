// cluster.go 从采集段落自动识别 k8s 节点角色与集群归属。
//
// 判定口径（准确性优先）：
//   - 角色只看**进程 comm**（不是 args 子串——采集脚本自身就带 kubelet 等关键词，子串匹配会全员误报）
//   - 主机层信号（unit/静态 Pod 清单/监听端口/kubeconfig/CA 哈希）。
//   - 端口只是佐证：6443 单独出现不判控制面，10250 单独出现不判 worker。
//   - 集群归属优先用 CA 证书哈希（同集群同 CA），其次 kubeconfig 的 server 端点，最后才用 name。
//   - 不读 kubeconfig 正文：采集端只输出 server/name 行，client-key-data / token 不进平台。
package hostsec

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// clusterInfo 一台主机的集群归属与角色。
type clusterInfo struct {
	Cluster    string   `json:"cluster,omitempty"`
	Role       string   `json:"role,omitempty"`       // control-plane / worker / etcd / k8s-installed / non-k8s
	Confidence string   `json:"confidence,omitempty"` // high / medium / low
	Evidence   []string `json:"evidence,omitempty"`
}

// roleLabel 角色展示名。
func roleLabel(role string) string {
	switch role {
	case "control-plane":
		return "控制面"
	case "worker":
		return "工作节点"
	case "etcd":
		return "etcd 节点"
	case "k8s-installed":
		return "已安装未入集群"
	case "non-k8s":
		return "非 k8s"
	}
	return nonEmpty(role, "未知")
}

type procSig struct {
	comm string
	args string
}

// parseProcSignals 只取 PROC 段里 pid 开头的行（comm 在第 6 列）。
// comm 会被内核截到 15 字符：kube-controller-manager 实际是 kube-controller，所以判定用前缀。
func parseProcSignals(out string) []procSig {
	var sigs []procSig
	for _, l := range splitLines(out) {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "---") || strings.HasPrefix(t, "===") {
			continue
		}
		f := strings.Fields(t)
		if len(f) < 6 {
			continue
		}
		if _, err := strconv.Atoi(f[0]); err != nil {
			continue
		}
		args := ""
		if len(f) > 6 {
			args = strings.Join(f[6:], " ")
		}
		sigs = append(sigs, procSig{comm: strings.ToLower(f[5]), args: args})
	}
	return sigs
}

type unitState struct {
	active  string
	enabled string
}

type k8sSig struct {
	units       map[string]unitState
	bins        map[string]string
	kubeconfigs []string
	servers     []string
	names       []string
	caData      []string // certificate-authority-data 的前缀（集群级常量，托管集群靠它归组）
	caHashes    []string
	runtimes    []string
	cni         []string
	manifests   []string
	hostname    string
}

// parseK8SSection 解析采集端 K8S 段的显式前缀行。
func parseK8SSection(out string) k8sSig {
	s := k8sSig{units: map[string]unitState{}, bins: map[string]string{}}
	for _, l := range splitLines(out) {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "hostname: "):
			s.hostname = strings.TrimSpace(strings.TrimPrefix(t, "hostname: "))
		case strings.HasPrefix(t, "unit: "):
			f := strings.Fields(t)
			if len(f) >= 2 {
				st := unitState{}
				for _, x := range f[2:] {
					if v, ok := strings.CutPrefix(x, "active="); ok {
						st.active = v
					}
					if v, ok := strings.CutPrefix(x, "enabled="); ok {
						st.enabled = v
					}
				}
				s.units[f[1]] = st
			}
		case strings.HasPrefix(t, "bin: "):
			f := strings.Fields(t)
			if len(f) >= 3 {
				s.bins[f[1]] = f[2]
			}
		case strings.HasPrefix(t, "manifest: "):
			s.manifests = append(s.manifests, strings.TrimSpace(strings.TrimPrefix(t, "manifest: ")))
		case strings.HasPrefix(t, "kubeconfig: "):
			f := strings.Fields(t)
			if len(f) >= 2 {
				s.kubeconfigs = append(s.kubeconfigs, f[1])
			}
			for _, x := range f[2:] {
				if v, ok := strings.CutPrefix(x, "server="); ok && v != "" {
					s.servers = append(s.servers, v)
				}
				if v, ok := strings.CutPrefix(x, "name="); ok && v != "" {
					s.names = append(s.names, v)
				}
				if v, ok := strings.CutPrefix(x, "ca="); ok && v != "" {
					s.caData = append(s.caData, v)
				}
			}
		case strings.HasPrefix(t, "ca: "):
			f := strings.Fields(t)
			if len(f) >= 3 {
				s.caHashes = append(s.caHashes, f[2])
			}
		case strings.HasPrefix(t, "runtime: "):
			f := strings.Fields(t)
			if len(f) >= 2 {
				s.runtimes = append(s.runtimes, f[1])
			}
		case strings.HasPrefix(t, "cni: "):
			s.cni = append(s.cni, strings.TrimSpace(strings.TrimPrefix(t, "cni: ")))
		}
	}
	return s
}

// k8sPortRe 只取监听面（NET/PORTMAP）里的 k8s 端口：前面是 : 或 =，后面不能还是数字。
var k8sPortRe = regexp.MustCompile(`(?:[:=])(6443|10250|10257|10259|2379|2380|10248)(?:[^0-9]|$)`)

// listenedK8SPorts 从 NET（ss -tunlp）与 PORTMAP（port=）取端口佐证。
func listenedK8SPorts(sec sections) map[string]bool {
	ports := map[string]bool{}
	for _, text := range []string{sec.Get("NET"), sec.Get("PORTMAP")} {
		for _, m := range k8sPortRe.FindAllStringSubmatch(text, -1) {
			ports[m[1]] = true
		}
	}
	return ports
}

// detectCluster 自动识别节点角色与集群归属。纯函数，老快照（无 K8S 段）也能从 PROC/NET/UNITS 判出大半。
func detectCluster(sec sections) clusterInfo {
	ci := clusterInfo{Role: "non-k8s", Confidence: "high"}
	procs := parseProcSignals(sec.Get("PROC"))
	k := parseK8SSection(sec.Get("K8S"))
	ports := listenedK8SPorts(sec)

	hasComm := func(prefix string) bool {
		for _, p := range procs {
			if strings.HasPrefix(p.comm, prefix) {
				return true
			}
		}
		return false
	}
	hasArg := func(prefix, word string) bool {
		for _, p := range procs {
			if strings.HasPrefix(p.comm, prefix) &&
				(strings.Contains(" "+strings.ToLower(p.args), " "+word) || strings.HasPrefix(strings.ToLower(p.args), word)) {
				return true
			}
		}
		return false
	}
	unitActive := func(name string) bool { return k.units[name].active == "active" }
	unitExists := func(name string) bool { _, ok := k.units[name]; return ok }

	legacy := strings.ToLower(sec.Get("UNITS") + "\n" + sec.Get("AUTOSTART"))
	legacyUnit := func(name string) bool { return strings.Contains(legacy, name+".service") }

	var ev []string
	addEv := func(s string) {
		if s == "" || len(ev) >= 10 || containsStr(ev, s) {
			return
		}
		ev = append(ev, s)
	}

	// ---- 控制面信号 ----
	cpProc := false
	for _, p := range procs {
		switch {
		case strings.HasPrefix(p.comm, "kube-apiserver"):
			cpProc = true
			addEv("proc kube-apiserver")
		case strings.HasPrefix(p.comm, "kube-controller"):
			cpProc = true
			addEv("proc kube-controller-manager")
		case strings.HasPrefix(p.comm, "kube-scheduler"):
			cpProc = true
			addEv("proc kube-scheduler")
		}
	}
	cpManifest := false
	for _, m := range k.manifests {
		switch {
		case strings.HasPrefix(m, "kube-apiserver"):
			cpManifest = true
		case strings.HasPrefix(m, "kube-controller-manager"):
			cpManifest = true
		case strings.HasPrefix(m, "kube-scheduler"):
			cpManifest = true
		case strings.HasPrefix(m, "etcd"):
			cpManifest = true
		}
		addEv("manifest " + m)
	}
	cpUnit := unitActive("k3s") || unitActive("rke2-server") || unitActive("k0scontroller") || unitActive("microk8s") ||
		hasArg("k3s", "server") || hasArg("rke2", "server") || hasArg("k0s", "controller")
	if cpUnit {
		addEv("k3s/rke2/k0s 控制面 unit")
	}
	cpPort := ports["6443"] || ports["10257"] || ports["10259"]
	if cpPort {
		for _, p := range []string{"6443", "10257", "10259"} {
			if ports[p] {
				addEv("port " + p)
			}
		}
	}

	// ---- 工作节点信号 ----
	kubeletProc := hasComm("kubelet")
	if kubeletProc {
		addEv("proc kubelet")
	}
	kubeletUnit := unitActive("kubelet") || legacyUnit("kubelet")
	if kubeletUnit {
		addEv("unit kubelet")
	}
	workerUnit := unitActive("k3s-agent") || unitActive("rke2-agent") || unitActive("k0sworker") ||
		hasArg("k3s", "agent") || hasArg("rke2", "agent") || hasArg("k0s", "worker")
	if workerUnit {
		addEv("k3s/rke2/k0s agent unit")
	}
	if ports["10250"] {
		addEv("port 10250")
	}

	// ---- etcd 独立节点 ----
	etcd := hasComm("etcd") || ports["2379"] || ports["2380"]
	if etcd {
		addEv("proc/port etcd")
	}

	// ---- 集群归属 ----
	caHash := ""
	for _, h := range k.caHashes {
		if len(h) >= 12 {
			caHash = h[:12]
			break
		}
		if h != "" {
			caHash = h
			break
		}
	}
	endpoint := ""
	if len(k.servers) > 0 {
		endpoint = normalizeEndpoint(k.servers[0])
	}
	if endpoint == "" {
		for _, p := range procs {
			if s := serverFromArgs(p.args); s != "" {
				endpoint = normalizeEndpoint(s)
				break
			}
		}
	}
	switch {
	case caHash != "":
		ci.Cluster = "ca:" + caHash
		addEv("ca " + caHash)
	case len(k.caData) > 0:
		// 托管集群（EKS/ACK 等）通常没有本地 ca.crt，但 kubelet.conf 的 CA data 是集群级常量。
		ci.Cluster = "ca-data:" + k.caData[0]
		addEv("ca-data " + k.caData[0])
	case endpoint != "":
		ci.Cluster = "endpoint:" + endpoint
		addEv("endpoint " + endpoint)
	case len(k.names) > 0:
		ci.Cluster = "name:" + k.names[0]
		addEv("name " + k.names[0])
	}
	for _, r := range k.runtimes {
		addEv("runtime " + r)
	}
	for _, c := range k.cni {
		addEv("cni " + c)
	}

	// ---- 角色定级（端口单独出现不下结论） ----
	switch {
	case cpProc || cpManifest || cpUnit:
		ci.Role = "control-plane"
		signals := 0
		for _, b := range []bool{cpProc, cpManifest, cpUnit, cpPort} {
			if b {
				signals++
			}
		}
		ci.Confidence = "medium"
		if signals >= 2 {
			ci.Confidence = "high"
		}
	case kubeletProc || kubeletUnit || workerUnit:
		ci.Role = "worker"
		ci.Confidence = "medium"
		if (kubeletProc || kubeletUnit) && (ports["10250"] || len(k.kubeconfigs) > 0 || k.bins["kubelet"] != "") {
			ci.Confidence = "high"
		}
	case etcd:
		ci.Role = "etcd"
		ci.Confidence = "medium"
	case k.bins["kubelet"] != "" || unitExists("kubelet") || legacyUnit("kubelet"):
		ci.Role = "k8s-installed"
		ci.Confidence = "low"
		addEv("kubelet 已安装但未运行/未入集群")
	}
	if ci.Role == "non-k8s" {
		ci.Cluster = ""
		ev = nil
	}
	ci.Evidence = ev
	return ci
}

// normalizeEndpoint 端点归一：去协议、去尾斜杠，保证同集群的 server 串能对齐。
func normalizeEndpoint(s string) string {
	s = strings.TrimSpace(strings.Trim(s, `"'`))
	for _, p := range []string{"https://", "http://", "tcp://"} {
		s = strings.TrimPrefix(s, p)
	}
	return strings.TrimSuffix(s, "/")
}

// serverFromArgs 从 k3s/rke2 agent 的 `--server https://...` 取集群端点。
func serverFromArgs(args string) string {
	for _, f := range strings.Fields(args) {
		if v, ok := strings.CutPrefix(f, "--server="); ok {
			return v
		}
	}
	if i := strings.Index(args, "--server "); i >= 0 {
		if rest := strings.Fields(args[i+len("--server "):]); len(rest) > 0 {
			return rest[0]
		}
	}
	return ""
}

// clusterFindings 把自动识别结果作为一条 info 发现项展示（非 k8s 主机不产生噪音）。
func clusterFindings(sec sections) []Finding {
	ci := detectCluster(sec)
	if ci.Role == "" || ci.Role == "non-k8s" {
		return nil
	}
	f := Finding{
		Module:   "集群角色",
		Level:    "info",
		Title:    fmt.Sprintf("节点角色：k8s %s（集群 %s，置信度 %s）", roleLabel(ci.Role), nonEmpty(ci.Cluster, "未知"), ci.Confidence),
		Detail:   "自动识别依据：" + strings.Join(ci.Evidence, "；"),
		Evidence: ci.Evidence,
	}
	if ci.Role == "k8s-installed" {
		f.Advice = "已安装 kubelet 但未运行或未加入集群：确认是废弃节点还是待加入节点"
	}
	return []Finding{f}
}
