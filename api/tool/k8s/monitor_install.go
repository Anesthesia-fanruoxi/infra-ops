package k8s

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"infra-ops/store"
)

const monitorNS = "infra-ops-addons"

const defaultClusterName = "Kubernetes 集群"

func scrapeConfigFor() string {
	return `global:
  scrape_interval: 15s
  scrape_timeout: 10s
scrape_configs:
- job_name: vmagent
  static_configs:
  - targets: ["localhost:8429"]
- job_name: kube-state-metrics
  static_configs:
  - targets: ["kube-state-metrics:8080"]
- job_name: node-exporter
  kubernetes_sd_configs:
  - role: pod
    namespaces:
      names: [infra-ops-addons]
  relabel_configs:
  - source_labels: [__meta_kubernetes_pod_label_app, __meta_kubernetes_pod_phase]
    regex: "node-exporter;Running"
    action: keep
  - source_labels: [__meta_kubernetes_pod_node_name]
    target_label: node
- job_name: cadvisor
  scheme: https
  metrics_path: /metrics/cadvisor
  bearer_token_file: /var/run/secrets/kubernetes.io/serviceaccount/token
  tls_config:
    ca_file: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
  kubernetes_sd_configs:
  - role: node
  relabel_configs:
  - source_labels: [__meta_kubernetes_node_name]
    target_label: node
- job_name: kubelet-volumes
  scheme: https
  metrics_path: /metrics
  bearer_token_file: /var/run/secrets/kubernetes.io/serviceaccount/token
  tls_config:
    ca_file: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
  kubernetes_sd_configs:
  - role: node
  relabel_configs:
  - source_labels: [__meta_kubernetes_node_name]
    target_label: node
  metric_relabel_configs:
  - source_labels: [__name__]
    regex: "kubelet_volume_stats_(capacity_bytes|used_bytes|available_bytes|inodes|inodes_used|inodes_free)"
    action: keep
- job_name: cilium-hubble
  kubernetes_sd_configs:
  - role: endpoints
    namespaces:
      names: [kube-system]
  relabel_configs:
  - source_labels: [__meta_kubernetes_service_name]
    regex: hubble-metrics
    action: keep
  - source_labels: [__meta_kubernetes_endpoint_ready]
    regex: "true"
    action: keep
  metric_relabel_configs:
  - source_labels: [__name__]
    regex: "hubble_.*"
    action: keep
`
}

// 兼容旧调用方。
const scrapeConfig = ""

var monitorLimits = map[string][2]string{
	"vmsingle": {"2", "4Gi"}, "vmagent": {"1", "1Gi"}, "node-exporter": {"200m", "256Mi"},
	"kube-state-metrics": {"500m", "512Mi"}, "vmalert": {"500m", "512Mi"}, "alertmanager": {"200m", "256Mi"},
	"notify-adapter": {"200m", "256Mi"}, "cert-prober": {"100m", "128Mi"},
}

func monitorResources(storageClass string, clusterName string) []monitorResource {
	return monitorResourcesWithExpansion(storageClass, clusterName, 0)
}
func monitorResourcesWithExpansion(storageClass string, clusterName string, maxGi int) []monitorResource {
	if clusterName == "" {
		clusterName = defaultClusterName
	}
	var plan []monitorResource
	add := func(api, kind, plural, name string, global bool, fields object) {
		path := "/apis/" + api
		if api == "v1" {
			path = "/api/v1"
		}
		meta := object{"name": name, "labels": object{"app.kubernetes.io/managed-by": "infra-ops"}}
		if !global {
			meta["namespace"] = monitorNS
			path += "/namespaces/" + monitorNS
		}
		fields["apiVersion"] = api
		fields["kind"] = kind
		fields["metadata"] = meta
		plan = append(plan, monitorResource{path + "/" + plural, fields})
	}
	add("v1", "Namespace", "namespaces", monitorNS, true, object{})

	const rbac = "rbac.authorization.k8s.io/v1"
	type saSpec struct {
		name  string
		rules []object
	}
	sas := []saSpec{
		{"vmagent", []object{
			{"apiGroups": []string{""}, "resources": []string{"nodes", "pods", "services", "endpoints"}, "verbs": []string{"list", "watch", "get"}},
			{"apiGroups": []string{""}, "resources": []string{"nodes/metrics"}, "verbs": []string{"get"}},
		}},
		{"kube-state-metrics", []object{
			{"apiGroups": []string{""}, "resources": []string{"nodes", "pods", "persistentvolumeclaims", "resourcequotas", "services"}, "verbs": []string{"list", "watch", "get"}},
			{"apiGroups": []string{"apps"}, "resources": []string{"deployments", "daemonsets", "statefulsets", "replicasets"}, "verbs": []string{"list", "watch", "get"}},
		}},
		{"cert-prober", []object{
			{"apiGroups": []string{""}, "resources": []string{"nodes"}, "verbs": []string{"list", "get"}},
		}},
	}
	for _, sa := range sas {
		add("v1", "ServiceAccount", "serviceaccounts", sa.name, false, object{})
		role := "infra-ops-addons-" + sa.name
		add(rbac, "ClusterRole", "clusterroles", role, true, object{"rules": sa.rules})
		add(rbac, "ClusterRoleBinding", "clusterrolebindings", role, true, object{
			"roleRef":  object{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": role},
			"subjects": []object{{"kind": "ServiceAccount", "namespace": monitorNS, "name": sa.name}},
		})
	}

	defaultRules := defaultAlertRules()
	rulesYAML, _ := generateRulesYAML(defaultRules)
	rulesModel, _ := json.Marshal(rulesDocument{Version: 1, Rules: defaultRules})
	channelsInit := base64.StdEncoding.EncodeToString([]byte(`{"channels":[]}`))

	add("v1", "ConfigMap", "configmaps", "scrape", false, object{"data": object{"scrape.yml": scrapeConfigFor()}})
	add("v1", "ConfigMap", "configmaps", rulesConfigMap, false, object{"data": object{"rules.yml": rulesYAML, "model.json": string(rulesModel)}})
	add("v1", "ConfigMap", "configmaps", "alertmanager-config", false, object{"data": object{"alertmanager.yml": alertmanagerConfig}})
	add("v1", "ConfigMap", "configmaps", "notify-adapter-script", false, object{"data": object{"adapter.py": notifyAdapterScript}})
	add("v1", "ConfigMap", "configmaps", "cert-prober-script", false, object{"data": object{"prober.py": certProberScript}})
	add("v1", "Secret", "secrets", channelsSecret, false, object{"type": "Opaque", "data": object{"channels.json": channelsInit}})

	add("v1", "PersistentVolumeClaim", "persistentvolumeclaims", "vm-data", false, object{"spec": object{"storageClassName": storageClass, "accessModes": []string{"ReadWriteOnce"}, "resources": object{"requests": object{"storage": "20Gi"}}}})
	add("v1", "PersistentVolumeClaim", "persistentvolumeclaims", "alertmanager-data", false, object{"spec": object{"storageClassName": storageClass, "accessModes": []string{"ReadWriteOnce"}, "resources": object{"requests": object{"storage": "1Gi"}}}})
	add("v1", "PersistentVolumeClaim", "persistentvolumeclaims", "notify-adapter-data", false, object{"spec": object{"storageClassName": storageClass, "accessModes": []string{"ReadWriteOnce"}, "resources": object{"requests": object{"storage": "1Gi"}}}})

	type component struct {
		name, image string
		port        int
		args        []string
		env         []object
		readOnly    bool
	}
	components := []component{
		{"vmsingle", "victoriametrics/victoria-metrics:v1.158.0", 8428, []string{"-storageDataPath=/storage", "-retentionPeriod=7d"}, nil, false},
		{"kube-state-metrics", "registry.k8s.io/kube-state-metrics/kube-state-metrics:v2.15.0", 8080, []string{"--resources=pods,nodes,deployments,daemonsets,statefulsets,replicasets,resourcequotas,persistentvolumeclaims"}, nil, false},
		{"node-exporter", "quay.io/prometheus/node-exporter:v1.9.1", 9100, []string{"--path.procfs=/host/proc", "--path.sysfs=/host/sys", "--path.rootfs=/host/root"}, nil, false},
		{"vmagent", "victoriametrics/vmagent:v1.158.0", 8429, []string{"-promscrape.config=/config/scrape.yml", "-remoteWrite.url=http://vmsingle:8428/api/v1/write", "-remoteWrite.tmpDataPath=/tmp/queue", "-remoteWrite.maxDiskUsagePerURL=1GiB"}, nil, false},
		{"vmalert", "victoriametrics/vmalert:v1.158.0", 8080, []string{"-rule=/config/rules.yml", "-datasource.url=http://vmsingle:8428", "-notifier.url=http://alertmanager:9093", "-evaluationInterval=30s", "-httpListenAddr=:8080"}, nil, false},
		{"alertmanager", "quay.io/prometheus/alertmanager:v0.28.1", 9093, []string{"--config.file=/config/alertmanager.yml", "--storage.path=/alertmanager", "--web.listen-address=:9093", "--cluster.listen-address="}, nil, false},
		{"notify-adapter", "python:3.15-alpine", 8080, []string{"python", "/app/adapter.py"}, []object{{"name": "CLUSTER_NAME", "value": clusterName}, {"name": "DATA_DIR", "value": "/data"}, {"name": "CHANNELS_FILE", "value": "/config/secret/channels.json"}, {"name": "HOME", "value": "/tmp"}, {"name": "PYTHONUNBUFFERED", "value": "1"}, {"name": "PYTHONDONTWRITEBYTECODE", "value": "1"}}, true},
		{"cert-prober", "python:3.15-alpine", 0, []string{"python", "/app/prober.py"}, []object{{"name": "VM_IMPORT_URL", "value": "http://vmsingle:8428/api/v1/import/prometheus"}, {"name": "PROBE_INTERVAL", "value": "300"}, {"name": "HOME", "value": "/tmp"}, {"name": "PYTHONUNBUFFERED", "value": "1"}, {"name": "PYTHONDONTWRITEBYTECODE", "value": "1"}}, true},
	}
	for _, a := range components {
		labels := object{"app": a.name, "app.kubernetes.io/part-of": "infra-ops-monitor"}
		if a.port > 0 && a.name != "node-exporter" {
			add("v1", "Service", "services", a.name, false, object{"spec": object{"selector": labels, "ports": []object{{"port": a.port, "name": "http"}}}})
		}
		container := object{
			"name": a.name, "image": a.image, "args": a.args,
			"securityContext": object{"allowPrivilegeEscalation": false, "capabilities": object{"drop": []string{"ALL"}}},
			"resources":       object{"requests": object{"cpu": "50m", "memory": "64Mi"}, "limits": object{"cpu": monitorLimits[a.name][0], "memory": monitorLimits[a.name][1]}},
		}
		if a.port > 0 {
			container["ports"] = []object{{"containerPort": a.port}}
			container["readinessProbe"] = object{"tcpSocket": object{"port": a.port}}
		}
		if len(a.env) > 0 {
			container["env"] = a.env
		}
		if a.readOnly {
			obj(container["securityContext"])["readOnlyRootFilesystem"] = true
		}
		pod := object{
			"containers": []object{container}, "automountServiceAccountToken": false,
			"securityContext": object{"runAsNonRoot": true, "runAsUser": 65534, "fsGroup": 65534, "seccompProfile": object{"type": "RuntimeDefault"}},
		}
		spec := object{"selector": object{"matchLabels": labels}, "template": object{"metadata": object{"labels": labels}, "spec": pod}}
		if a.name == "vmagent" || a.name == "kube-state-metrics" || a.name == "cert-prober" {
			pod["serviceAccountName"] = a.name
			pod["automountServiceAccountToken"] = true
		}
		switch a.name {
		case "node-exporter":
			pod["nodeSelector"] = object{"kubernetes.io/os": "linux"}
			pod["tolerations"] = []object{{"operator": "Exists", "effect": "NoSchedule"}}
			pod["volumes"] = []object{
				{"name": "proc", "hostPath": object{"path": "/proc", "type": "Directory"}},
				{"name": "sys", "hostPath": object{"path": "/sys", "type": "Directory"}},
				{"name": "root", "hostPath": object{"path": "/", "type": "Directory"}},
			}
			container["volumeMounts"] = []object{
				{"name": "proc", "mountPath": "/host/proc", "readOnly": true},
				{"name": "sys", "mountPath": "/host/sys", "readOnly": true},
				{"name": "root", "mountPath": "/host/root", "readOnly": true},
			}
			add("apps/v1", "DaemonSet", "daemonsets", a.name, false, object{"spec": spec})
			continue
		case "vmsingle":
			pod["volumes"] = []object{{"name": "data", "persistentVolumeClaim": object{"claimName": "vm-data"}}}
			container["volumeMounts"] = []object{{"name": "data", "mountPath": "/storage"}}
			spec["strategy"] = object{"type": "Recreate"}
		case "vmagent":
			pod["volumes"] = []object{{"name": "config", "configMap": object{"name": "scrape"}}}
			container["volumeMounts"] = []object{{"name": "config", "mountPath": "/config", "readOnly": true}}
			templateMeta := obj(spec["template"].(object)["metadata"])
			templateMeta["annotations"] = object{"infra-ops.io/scrape-config": revision([]byte(scrapeConfigFor()))}
		case "vmalert":
			pod["volumes"] = []object{{"name": "config", "configMap": object{"name": rulesConfigMap}}}
			container["volumeMounts"] = []object{{"name": "config", "mountPath": "/config", "readOnly": true}}
		case "alertmanager":
			obj(obj(spec["template"])["metadata"])["annotations"] = object{"infra-ops.io/alertmanager-config": revision([]byte(alertmanagerConfig))}
			pod["volumes"] = []object{
				{"name": "config", "configMap": object{"name": "alertmanager-config"}},
				{"name": "data", "persistentVolumeClaim": object{"claimName": "alertmanager-data"}},
			}
			container["volumeMounts"] = []object{
				{"name": "config", "mountPath": "/config", "readOnly": true},
				{"name": "data", "mountPath": "/alertmanager"},
			}
		case "notify-adapter":
			obj(obj(spec["template"])["metadata"])["annotations"] = object{"infra-ops.io/notify-script": revision([]byte(notifyAdapterScript))}
			pod["volumes"] = []object{
				{"name": "script", "configMap": object{"name": "notify-adapter-script"}},
				{"name": "channels", "secret": object{"secretName": channelsSecret}},
				{"name": "data", "persistentVolumeClaim": object{"claimName": "notify-adapter-data"}},
				{"name": "tmp", "emptyDir": object{}},
			}
			container["volumeMounts"] = []object{
				{"name": "script", "mountPath": "/app", "readOnly": true},
				{"name": "channels", "mountPath": "/config/secret", "readOnly": true},
				{"name": "data", "mountPath": "/data"},
				{"name": "tmp", "mountPath": "/tmp"},
			}
		case "cert-prober":
			obj(obj(spec["template"])["metadata"])["annotations"] = object{"infra-ops.io/prober-script": revision([]byte(certProberScript))}
			pod["volumes"] = []object{
				{"name": "script", "configMap": object{"name": "cert-prober-script"}},
				{"name": "tmp", "emptyDir": object{}},
			}
			container["volumeMounts"] = []object{
				{"name": "script", "mountPath": "/app", "readOnly": true},
				{"name": "tmp", "mountPath": "/tmp"},
			}
		}
		add("apps/v1", "Deployment", "deployments", a.name, false, object{"spec": spec})
	}
	return configureExpansion(plan, maxGi)
}

// monitorPlan 兼容旧签名（强制执行 kubelet TLS 校验）。
func monitorPlan(storageClass string) []monitorResource {
	return monitorResources(storageClass, defaultClusterName)
}

type monitorResource struct {
	path string
	body object
}

type monitorApplyOptions struct {
	ExpandMax        int
	StorageClass     string
	Preview          bool
	Images           map[string]string
	ClusterName      string
	ImagePullSecrets []string
	PullSecretName   string
	RegistryServer   string
	RegistryUsername string
	RegistryPassword string
}

// normalizePullSecretOptions 校验私有仓库 imagePullSecrets 引用与可选的新建拉取凭证字段。
// 仓库密码只用于在集群内创建 kubernetes.io/dockerconfigjson Secret，不进入响应、日志或审计消息。
func normalizePullSecretOptions(opts *monitorApplyOptions) error {
	names := []string{}
	seen := map[string]bool{}
	addName := func(n string) error {
		n = strings.TrimSpace(n)
		if n == "" {
			return nil
		}
		if len(n) > 253 || !valid.MatchString(n) {
			return errors.New("镜像拉取 Secret 名称无效：仅支持小写字母、数字、点和短横线")
		}
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
		return nil
	}
	for _, n := range opts.ImagePullSecrets {
		if err := addName(n); err != nil {
			return err
		}
	}
	server := strings.TrimSpace(opts.RegistryServer)
	username := strings.TrimSpace(opts.RegistryUsername)
	password := opts.RegistryPassword
	creating := server != "" || username != "" || password != ""
	secretName := strings.TrimSpace(opts.PullSecretName)
	if creating {
		if server == "" || username == "" || password == "" {
			return errors.New("创建仓库拉取凭证需同时填写仓库地址、用户名和密码或访问令牌")
		}
		if len(server) > 512 || len(username) > 256 || len(password) > 4096 {
			return errors.New("仓库凭证字段过长")
		}
		if secretName == "" {
			secretName = "registry-pull-secret"
		}
		if err := addName(secretName); err != nil {
			return err
		}
		opts.PullSecretName = secretName
		opts.RegistryServer = server
		opts.RegistryUsername = username
	} else if secretName != "" {
		// 仅填写名称时按已有 Secret 引用处理。
		opts.PullSecretName = ""
		if err := addName(secretName); err != nil {
			return err
		}
	} else {
		opts.PullSecretName = ""
	}
	if len(names) > 10 {
		return errors.New("镜像拉取 Secret 数量过多（最多 10 个）")
	}
	opts.ImagePullSecrets = names
	return nil
}

func registryPullSecretResource(opts monitorApplyOptions) (monitorResource, bool, error) {
	if opts.PullSecretName == "" {
		return monitorResource{}, false, nil
	}
	auth := base64.StdEncoding.EncodeToString([]byte(opts.RegistryUsername + ":" + opts.RegistryPassword))
	config := object{"auths": object{opts.RegistryServer: object{"username": opts.RegistryUsername, "password": opts.RegistryPassword, "auth": auth}}}
	raw, err := json.Marshal(config)
	if err != nil {
		return monitorResource{}, false, errors.New("生成镜像拉取凭证失败")
	}
	body := object{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": object{
			"name": opts.PullSecretName, "namespace": monitorNS,
			"labels": object{"app.kubernetes.io/managed-by": "infra-ops", "app.kubernetes.io/part-of": "infra-ops-monitor"},
		},
		"type": "kubernetes.io/dockerconfigjson",
		"data": object{".dockerconfigjson": base64.StdEncoding.EncodeToString(raw)},
	}
	return monitorResource{path: "/api/v1/namespaces/" + monitorNS + "/secrets", body: body}, true, nil
}

func applyPullSecrets(plan []monitorResource, opts monitorApplyOptions) ([]monitorResource, error) {
	if secret, ok, err := registryPullSecretResource(opts); err != nil {
		return nil, err
	} else if ok {
		insertAt := len(plan)
		for i, r := range plan {
			if k := str(r.body["kind"]); k == "Deployment" || k == "DaemonSet" {
				insertAt = i
				break
			}
		}
		plan = append(plan, monitorResource{})
		copy(plan[insertAt+1:], plan[insertAt:])
		plan[insertAt] = secret
	}
	if len(opts.ImagePullSecrets) == 0 {
		return plan, nil
	}
	refs := make([]object, 0, len(opts.ImagePullSecrets))
	for _, name := range opts.ImagePullSecrets {
		refs = append(refs, object{"name": name})
	}
	for _, r := range plan {
		kind := str(r.body["kind"])
		if kind != "Deployment" && kind != "DaemonSet" {
			continue
		}
		pod := obj(obj(obj(r.body["spec"])["template"])["spec"])
		items := make([]object, len(refs))
		copy(items, refs)
		pod["imagePullSecrets"] = items
	}
	return plan, nil
}

type monitorInstallInput struct {
	ExpandMax             int
	AcceptedImpact        string
	NewStorage            *monitorSCInput
	StorageClass, Confirm string
	Images                map[string]string
	Preview               bool
	Preflight             bool
	SkipKubeletTLS        bool
	ImagePullSecrets      []string
	PullSecretName        string
	RegistryServer        string
	RegistryUsername      string
	RegistryPassword      string
}

func (h handler) installMonitoring(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	var in monitorInstallInput
	if c.ShouldBindJSON(&in) != nil || !valid.MatchString(in.StorageClass) || (!in.Preview && in.Confirm != monitorNS) {
		return nil, errors.New("请指定存储类并确认目标命名空间")
	}
	if in.SkipKubeletTLS {
		return nil, errors.New("采集器强制校验 Kubelet TLS 证书，不能跳过")
	}
	opts := monitorApplyOptions{
		ExpandMax: in.ExpandMax, StorageClass: in.StorageClass, Preview: in.Preview, Images: in.Images,
		ImagePullSecrets: in.ImagePullSecrets, PullSecretName: in.PullSecretName,
		RegistryServer: in.RegistryServer, RegistryUsername: in.RegistryUsername, RegistryPassword: in.RegistryPassword,
	}
	if err := normalizePullSecretOptions(&opts); err != nil {
		return nil, err
	}
	opts.ClusterName = clusterNameFor(c.Param("id"))
	if cfg := in.NewStorage; cfg != nil {
		if cfg.Name != in.StorageClass || (cfg.Type != "nfs" && cfg.Type != "nas") || cfg.Image == "" || cfg.MountPath == "" {
			return nil, errors.New("请核对存储类和供给器镜像")
		}
		cfg.Preview = true
		cfg.pull = &opts
	}
	if in.Preview {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Minute)
		defer cancel()
		return v.executeMonitorInstall(ctx, in, opts, nil)
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		return nil, errors.New("无效的集群 ID")
	}
	steps := []monitorInstallStep{
		{Key: "prepare", Label: "校验存储类、凭据与集群连接"},
		{Key: "preflight", Label: "复查节点就绪与资源影响"},
		{Key: "namespace", Label: "创建命名空间并校验资源准入"},
	}
	if in.NewStorage != nil {
		steps = append(steps, monitorInstallStep{Key: "storage", Label: "创建存储类与 NFS/NAS 供给器"})
	}
	steps = append(steps, monitorInstallStep{Key: "apply", Label: "部署监控组件"})
	if err := monitorInstallTasks.begin(id, steps); err != nil {
		return nil, err
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		progress := func(phase, message string) {
			monitorInstallTasks.update(id, phase, message)
		}
		result, err := v.executeMonitorInstall(ctx, in, opts, progress)
		in.RegistryPassword = ""
		opts.RegistryPassword = ""
		var plan []string
		if err == nil {
			plan, _ = result.([]string)
		}
		monitorInstallTasks.finish(id, plan, err)
	}()
	return object{"accepted": true, "task": monitorInstallTasks.view(id)}, nil
}

func (v connection) executeMonitorInstall(ctx context.Context, in monitorInstallInput, opts monitorApplyOptions, progress func(phase, message string)) (any, error) {
	if progress == nil {
		progress = func(string, string) {}
	}
	progress("prepare", "正在检查存储类、镜像拉取凭据与集群连接…")
	var sc []byte
	var storageReport object
	var err error
	if cfg := in.NewStorage; cfg != nil {
		progress("prepare", "正在校验存储类与供给器配置…")
		storageReport, err = v.provisionMonitorSC(ctx, *cfg)
		if err != nil {
			return nil, err
		}
		sc = mustJSONBytes(storageReport["storageClass"])
	} else {
		sc, err = v.request(ctx, clusterPaths["storageclasses"]+"/"+in.StorageClass, "")
		if err != nil {
			return nil, fmt.Errorf("存储类不可用：%w", err)
		}
	}
	if in.ExpandMax != 0 {
		var storage object
		if in.ExpandMax <= 20 || in.ExpandMax > 16384 || json.Unmarshal(sc, &storage) != nil || storage["allowVolumeExpansion"] != true || storage["provisioner"] == "kubernetes.io/no-provisioner" {
			return nil, errors.New("自动扩容需要允许扩容的动态存储类，上限为 21 至 16384 GiB")
		}
	}
	if _, _, err := v.vmSource(ctx); err != nil {
		return nil, err
	}
	for _, name := range opts.ImagePullSecrets {
		if name == opts.PullSecretName {
			continue
		}
		if _, err := v.request(ctx, "/api/v1/namespaces/"+monitorNS+"/secrets/"+name, ""); err != nil {
			if errors.Is(err, apiStatus(404)) {
				return nil, fmt.Errorf("镜像拉取 Secret %s 不存在于命名空间 %s，请先创建该 Secret，或填写仓库凭证由套件创建", name, monitorNS)
			}
			return nil, fmt.Errorf("检查镜像拉取 Secret %s 失败：%w", name, err)
		}
	}
	if !in.Preview {
		progress("preflight", "正在复查节点就绪与资源影响…")
		nodes, e := v.request(ctx, "/api/v1/nodes", "")
		if e != nil {
			return nil, fmt.Errorf("确认前无法复查节点：%w", e)
		}
		nr, e := monitorNodeReport(nodes)
		if e != nil {
			return nil, e
		}
		count := nr["pods"].(int)
		if in.NewStorage != nil {
			count++
		}
		level := str(v.installImpact(ctx, nodes, count)["impact"])
		if level != "ok" && in.AcceptedImpact != level {
			return nil, errors.New("集群影响等级变化或未确认，请重新核对资源压力")
		}
		progress("namespace", "正在创建专用命名空间并校验资源权限…")
		if err := v.prepareMonitorNamespace(ctx, opts); err != nil {
			return nil, fmt.Errorf("资源准入校验失败，未部署监控组件：%w", err)
		}
		if in.NewStorage != nil {
			progress("storage", "正在创建存储类与 NFS/NAS 供给器…")
			in.NewStorage.Preview = false
			if _, err = v.provisionMonitorSC(ctx, *in.NewStorage); err != nil {
				return nil, err
			}
		}
	}
	progress("apply", "正在部署监控组件…")
	plan, err := v.applyMonitorSuite(ctx, opts)
	if storageReport != nil {
		plan = append(storageReport["plan"].([]string), plan...)
		if err != nil && !in.Preview {
			return nil, fmt.Errorf("存储类 %s 已创建，重试请改选该已有存储类。%w", in.StorageClass, err)
		}
	}
	if err != nil || !in.Preview || !in.Preflight {
		return plan, err
	}
	nodes, err := v.request(ctx, "/api/v1/nodes", "")
	if err != nil {
		return nil, fmt.Errorf("无法检查节点，请核对节点列表读取权限和集群连接：%w", err)
	}
	report, err := monitorPreflight(sc, nodes, plan)
	if err == nil && storageReport != nil {
		report["newStorage"] = storageReport
		report["pods"] = report["pods"].(int) + 1
	}
	if err == nil {
		report["pressure"] = v.installImpact(ctx, nodes, report["pods"].(int))
	}
	return report, err
}

// The opening step only reads cluster state. Admission dry-runs need the final image and storage selections.
func (h handler) monitorEnvironment(c *gin.Context) (any, error) {
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	var nodes, pods, ds []byte
	var nodesErr, podErr, dsErr error
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		nodes, nodesErr = v.request(ctx, "/api/v1/nodes", "")
	}()
	go func() {
		defer wg.Done()
		pods, podErr = v.request(ctx, "/api/v1/pods?fieldSelector=status.phase%21%3DSucceeded%2Cstatus.phase%21%3DFailed", "")
	}()
	go func() {
		defer wg.Done()
		ds, dsErr = v.request(ctx, "/apis/apps/v1/daemonsets", "")
	}()
	wg.Wait()
	if nodesErr != nil {
		return nil, fmt.Errorf("读取节点失败：%w", nodesErr)
	}
	report, err := monitorNodeReport(nodes)
	if err != nil {
		return nil, err
	}
	suitePods, _ := report["pods"].(int)
	podErrText, dsErrText := "", ""
	if podErr != nil {
		podErrText = podErr.Error()
	}
	if dsErr != nil {
		dsErrText = dsErr.Error()
	}
	report["limits"] = monitorLimits
	report["pressure"] = monitorPressureReport(nodes, pods, podErrText, suitePods)
	readConfig := func(ctx context.Context, namespace, name string) (map[string]string, error) {
		if !valid.MatchString(namespace) {
			return nil, errors.New("无效的命名空间")
		}
		raw, err := v.request(ctx, "/api/v1/namespaces/"+namespace+"/configmaps/"+name, "")
		if err != nil {
			return nil, err
		}
		var cm struct{ Data map[string]string }
		if json.Unmarshal(raw, &cm) != nil {
			return nil, errors.New("无法解析 ConfigMap")
		}
		return cm.Data, nil
	}
	netCtx, netCancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	report["network"] = monitorNetworkReport(netCtx, readConfig, nodes, pods, ds, podErrText, dsErrText)
	netCancel()
	raw, err := v.request(ctx, "/api/v1/namespaces/"+monitorNS, "")
	switch {
	case errors.Is(err, apiStatus(404)):
		report["namespace"] = "尚未创建，安装时创建"
	case err != nil:
		return nil, fmt.Errorf("检查命名空间失败：%w", err)
	default:
		var ns object
		if json.Unmarshal(raw, &ns) != nil {
			return nil, errors.New("无法解析命名空间")
		}
		meta := obj(ns["metadata"])
		if meta["deletionTimestamp"] != nil {
			return nil, errors.New("套件命名空间正在删除，请稍后重试")
		}
		if obj(meta["labels"])["app.kubernetes.io/managed-by"] != "infra-ops" && obj(meta["annotations"])["infra-ops.io/manifest"] == nil {
			return nil, errors.New("命名空间 " + monitorNS + " 已被其他资源占用，已停止")
		}
		report["namespace"] = "已有受管命名空间"
	}
	return report, nil
}

func monitorPreflight(sc, nodes []byte, plan []string) (object, error) {
	var storage object
	if json.Unmarshal(sc, &storage) != nil {
		return nil, errors.New("无法解析存储类")
	}
	report, err := monitorNodeReport(nodes)
	if err != nil {
		return nil, err
	}
	pending := 0
	for _, row := range plan {
		if strings.HasPrefix(row, "待创建 · ") {
			pending++
		}
	}
	report["pending"] = pending
	report["plan"] = plan
	report["expand"] = storage["allowVolumeExpansion"] == true
	report["driver"] = storage["provisioner"]
	report["nfsSubdir"] = strings.HasPrefix(str(storage["provisioner"]), "infra-ops.io/infra-ops-nfs-")
	report["binding"] = storage["volumeBindingMode"]
	report["reclaim"] = storage["reclaimPolicy"]
	return report, nil
}

func monitorNodeReport(nodes []byte) (object, error) {
	var list struct{ Items []object }
	if json.Unmarshal(nodes, &list) != nil {
		return nil, errors.New("无法解析节点列表")
	}
	linux, ready, sched := 0, 0, 0
	for _, node := range list.Items {
		meta := obj(node["metadata"])
		if obj(meta["labels"])["kubernetes.io/os"] != "linux" || meta["deletionTimestamp"] != nil {
			continue
		}
		linux++
		for _, condition := range arr(obj(node["status"])["conditions"]) {
			if c := obj(condition); c["type"] == "Ready" && c["status"] == "True" {
				ready++
				if obj(node["spec"])["unschedulable"] != true {
					sched++
				}
				break
			}
		}
	}
	if sched == 0 {
		return nil, errors.New("未找到就绪且未封锁的 Linux 节点，请检查节点状态后重新预检")
	}
	pods := 0
	for _, r := range monitorPlan("") {
		switch r.body["kind"] {
		case "Deployment":
			pods++
		case "DaemonSet":
			pods += linux
		}
	}
	return object{"linux": linux, "ready": ready, "sched": sched, "pods": pods}, nil
}

func clusterNameFor(id string) string {
	if store.DB == nil {
		return defaultClusterName
	}
	var name string
	if err := store.DB.QueryRow("SELECT name FROM k8s_clusters WHERE id=?", id).Scan(&name); err != nil || strings.TrimSpace(name) == "" {
		return defaultClusterName
	}
	return name
}

func (v connection) applyMonitor(ctx context.Context, storageClass string, preview bool) ([]string, error) {
	return v.applyMonitorSuite(ctx, monitorApplyOptions{StorageClass: storageClass, Preview: preview})
}

func (v connection) applyMonitorImages(ctx context.Context, storageClass string, preview bool, images map[string]string) ([]string, error) {
	return v.applyMonitorSuite(ctx, monitorApplyOptions{StorageClass: storageClass, Preview: preview, Images: images})
}

func (v connection) applyMonitorSuite(ctx context.Context, opts monitorApplyOptions) ([]string, error) {
	plan := monitorResourcesWithExpansion(opts.StorageClass, opts.ClusterName, opts.ExpandMax)
	plan, err := applyPullSecrets(plan, opts)
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	for _, r := range plan {
		if c := monitorContainer(r); c != nil {
			allowed[str(c["name"])] = true
		}
	}
	for name, image := range opts.Images {
		if !allowed[name] || len(image) > 1024 || !imageRef.MatchString(image) {
			return nil, fmt.Errorf("组件或镜像地址无效：%s", name)
		}
	}
	// 预检命名空间是否已存在，便于生成准确的预览与 dryRun 列表。
	existingNS := false
	if raw, err := v.request(ctx, "/api/v1/namespaces/"+monitorNS, ""); err == nil {
		var ns object
		if json.Unmarshal(raw, &ns) == nil {
			existingNS = true
			m := obj(ns["metadata"])
			if obj(m["labels"])["app.kubernetes.io/managed-by"] != "infra-ops" && obj(m["annotations"])["infra-ops.io/manifest"] == nil {
				return nil, errors.New("命名空间 " + monitorNS + " 已存在且不属于受管套件，已停止")
			}
		}
	} else if !errors.Is(err, apiStatus(404)) {
		return nil, fmt.Errorf("检查专用命名空间失败：%w", err)
	}

	names := []string{}
	for _, r := range plan {
		kind := str(r.body["kind"])
		meta := obj(r.body["metadata"])
		name := str(meta["name"])
		namespace := str(meta["namespace"])
		global := namespace == ""
		label := kind + "/" + name
		if c := monitorContainer(r); c != nil {
			if image := opts.Images[name]; image != "" {
				c["image"] = image
			}
			label += " → " + str(c["image"])
		}
		bodyHash := revision(mustJSONBytes(r.body))
		meta["annotations"] = object{"infra-ops.io/manifest": bodyHash}

		if kind == "Namespace" && existingNS {
			names = append(names, "保留 · "+label)
			continue
		}
		if !global && opts.Preview && !existingNS {
			names = append(names, "待创建 · "+label)
			continue
		}
		if opts.Preview {
			result, err := v.applyMonitorPreviewResource(ctx, r, kind, name, label, bodyHash, opts)
			if err != nil {
				return nil, err
			}
			names = append(names, result)
			continue
		}
		// 实际应用：先尝试创建，409 时按受管资源执行保留或原地更新。
		path := r.path
		payload := mustJSON(r.body)
		stream, err := v.openMethod(ctx, "POST", path, payload)
		if err == nil {
			stream.Close()
			names = append(names, "已创建 · "+label)
			continue
		}
		if !errors.Is(err, apiStatus(409)) {
			return nil, fmt.Errorf("%s 创建失败。已处理 %d / %d 项，已有资源保留，修复后可用相同存储类补装。%w", label, len(names), len(plan), err)
		}
		liveRaw, readErr := v.request(ctx, r.path+"/"+name, "")
		var live object
		if readErr != nil || json.Unmarshal(liveRaw, &live) != nil {
			return nil, fmt.Errorf("无法核对已有对象 %s", label)
		}
		if err := validateMonitorOwnership(live, r, opts); err != nil {
			return nil, fmt.Errorf("%s：%w", label, err)
		}
		if preserveMonitorResource(kind, name) {
			names = append(names, "保留 · "+label)
			continue
		}
		liveMeta := obj(live["metadata"])
		if kind == "Namespace" {
			names = append(names, "保留 · "+label)
			continue
		}
		if obj(liveMeta["annotations"])["infra-ops.io/manifest"] == bodyHash {
			names = append(names, "保留 · "+label)
			continue
		}
		patch := cloneObject(r.body)
		patchMeta := object{"resourceVersion": liveMeta["resourceVersion"]}
		for k, val := range obj(patch["metadata"]) {
			patchMeta[k] = val
		}
		if kind == "Deployment" || kind == "DaemonSet" {
			template := obj(obj(patch["spec"])["template"])
			tmeta := obj(template["metadata"])
			if tmeta == nil {
				tmeta = object{}
				template["metadata"] = tmeta
			}
			ann := obj(tmeta["annotations"])
			if ann == nil {
				ann = object{}
				tmeta["annotations"] = ann
			}
			ann["infra-ops.io/reload"] = time.Now().UTC().Format(time.RFC3339Nano)
		}
		patch["metadata"] = patchMeta
		patchRaw, _ := json.Marshal(patch)
		stream, err = v.openMethod(ctx, "PATCH", r.path+"/"+name, string(patchRaw))
		if err != nil {
			return nil, fmt.Errorf("%s 更新失败。已处理 %d / %d 项：%w", label, len(names), len(plan), err)
		}
		stream.Close()
		names = append(names, "已更新 · "+label)
	}
	return names, nil
}

func mustJSONBytes(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func cloneObject(src object) object {
	b, _ := json.Marshal(src)
	var out object
	_ = json.Unmarshal(b, &out)
	return out
}

func (v connection) applyMonitorPreviewResource(ctx context.Context, r monitorResource, kind, name, label, bodyHash string, opts monitorApplyOptions) (string, error) {
	// 先尝试 dryRun 创建；已存在时核对归属并决定保留/更新。
	stream, err := v.openMethod(ctx, "POST", r.path+"?dryRun=All", mustJSON(r.body))
	if err == nil {
		stream.Close()
		return "预检通过 · " + label, nil
	}
	if !errors.Is(err, apiStatus(409)) {
		return "", fmt.Errorf("%s 创建预检失败：%w", label, err)
	}
	liveRaw, readErr := v.request(ctx, r.path+"/"+name, "")
	var live object
	if readErr != nil || json.Unmarshal(liveRaw, &live) != nil {
		return "", fmt.Errorf("无法核对已有对象 %s", label)
	}
	if err := validateMonitorOwnership(live, r, opts); err != nil {
		return "", fmt.Errorf("%s：%w", label, err)
	}
	if preserveMonitorResource(kind, name) || kind == "Namespace" {
		return "保留 · " + label, nil
	}
	liveMeta := obj(live["metadata"])
	if kind == "Deployment" || kind == "DaemonSet" {
		if obj(obj(live["metadata"])["annotations"])["infra-ops.io/manifest"] == bodyHash {
			// 镜像等容器字段变化通过修改镜像入口处理；清单指纹一致则保留。
			return "保留 · " + label, nil
		}
	}
	if obj(liveMeta["annotations"])["infra-ops.io/manifest"] == bodyHash {
		return "保留 · " + label, nil
	}
	patch := cloneObject(r.body)
	patchMeta := object{"resourceVersion": liveMeta["resourceVersion"]}
	for k, val := range obj(patch["metadata"]) {
		patchMeta[k] = val
	}
	patch["metadata"] = patchMeta
	stream, err = v.openMethod(ctx, "PATCH", r.path+"/"+name+"?dryRun=All", mustJSON(patch))
	if err != nil {
		return "", fmt.Errorf("%s 更新预检失败：%w", label, err)
	}
	stream.Close()
	return "更新 · " + label, nil
}

func validateMonitorOwnership(live object, r monitorResource, opts monitorApplyOptions) error {
	meta := obj(live["metadata"])
	kind := str(r.body["kind"])
	if obj(meta["labels"])["app.kubernetes.io/managed-by"] != "infra-ops" || meta["deletionTimestamp"] != nil {
		return errors.New("已存在且不属于受管套件，已停止，未覆盖原资源")
	}
	desiredMeta := obj(r.body["metadata"])
	if str(meta["name"]) != str(desiredMeta["name"]) || str(meta["namespace"]) != str(desiredMeta["namespace"]) {
		return errors.New("资源身份不匹配")
	}
	if kind == "PersistentVolumeClaim" && opts.StorageClass != "" {
		liveSC := str(obj(live["spec"])["storageClassName"])
		if liveSC != "" && liveSC != opts.StorageClass {
			return fmt.Errorf("持久卷声明使用存储类 %s，与本存储类 %s 不一致，已停止，未覆盖原有数据卷", liveSC, opts.StorageClass)
		}
	}
	return nil
}

func preserveMonitorResource(kind, name string) bool {
	switch kind {
	case "Namespace", "PersistentVolumeClaim", "Secret":
		return true
	case "ConfigMap":
		return name == rulesConfigMap
	}
	return false
}

func monitorContainer(r monitorResource) object {
	kind, _ := r.body["kind"].(string)
	if kind != "Deployment" && kind != "DaemonSet" {
		return nil
	}
	pod := obj(obj(obj(r.body["spec"])["template"])["spec"])
	if containers, ok := pod["containers"].([]object); ok && len(containers) > 0 {
		return containers[0]
	}
	if containers := arr(pod["containers"]); len(containers) > 0 {
		return obj(containers[0])
	}
	return nil
}

func (v connection) monitorImages(ctx context.Context) (any, error) {
	rows := []object{}
	for _, r := range monitorResources("", defaultClusterName) {
		container := monitorContainer(r)
		if container == nil {
			continue
		}
		name := str(container["name"])
		kind := "deployments"
		if r.body["kind"] == "DaemonSet" {
			kind = "daemonsets"
		}
		row := object{"name": name, "kind": kind, "defaultImage": container["image"], "image": container["image"], "installed": false}
		rows = append(rows, row)
		raw, err := v.request(ctx, r.path+"/"+name, "")
		if errors.Is(err, apiStatus(404)) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败：%w", name, err)
		}
		var item object
		if json.Unmarshal(raw, &item) != nil {
			return nil, errors.New("控制器响应无效")
		}
		meta := obj(item["metadata"])
		template := obj(obj(item["spec"])["template"])
		if obj(meta["labels"])["app.kubernetes.io/managed-by"] != "infra-ops" || obj(obj(template["metadata"])["labels"])["app.kubernetes.io/part-of"] != "infra-ops-monitor" || meta["deletionTimestamp"] != nil {
			return nil, fmt.Errorf("%s 不属于可用的受管套件", name)
		}
		row["installed"] = true
		for index, c := range arr(obj(template["spec"])["containers"]) {
			if obj(c)["name"] == name {
				row["index"] = index
				row["previous"] = obj(c)["image"]
				row["image"] = obj(c)["image"]
				row["uid"] = meta["uid"]
				row["version"] = meta["resourceVersion"]
				break
			}
		}
		if row["previous"] == nil {
			return nil, fmt.Errorf("未找到容器 %s", name)
		}
	}
	return rows, nil
}

func (v connection) suiteInfo(ctx context.Context) (object, error) {
	info := object{"limits": monitorLimits, "namespace": monitorNS, "installed": false, "storageClass": "", "skipKubeletTLS": false, "components": []object{}}
	if raw, err := v.request(ctx, "/api/v1/namespaces/"+monitorNS, ""); err == nil {
		_ = raw
		info["installed"] = true
	}
	if raw, err := v.request(ctx, "/api/v1/namespaces/"+monitorNS+"/persistentvolumeclaims/vm-data", ""); err == nil {
		var pvc object
		if json.Unmarshal(raw, &pvc) == nil {
			info["storageClass"] = str(obj(pvc["spec"])["storageClassName"])
		}
	}
	if raw, err := v.request(ctx, "/api/v1/namespaces/"+monitorNS+"/configmaps/scrape", ""); err == nil {
		var cm object
		if json.Unmarshal(raw, &cm) == nil {
			info["skipKubeletTLS"] = strings.Contains(str(obj(cm["data"])["scrape.yml"]), "insecure_skip_verify: true")
		}
	}
	components := []object{}
	for _, r := range monitorResources("", defaultClusterName) {
		if monitorContainer(r) == nil {
			continue
		}
		meta := obj(r.body["metadata"])
		name := str(meta["name"])
		kind := "deployments"
		if r.body["kind"] == "DaemonSet" {
			kind = "daemonsets"
		}
		item := object{"name": name, "kind": str(r.body["kind"]), "installed": false}
		if raw, err := v.request(ctx, r.path+"/"+name, ""); err == nil {
			var live object
			if json.Unmarshal(raw, &live) == nil {
				if name == "cert-prober" {
					for _, cont := range arr(obj(obj(obj(live["spec"])["template"])["spec"])["containers"]) {
						for _, env := range arr(obj(cont)["env"]) {
							if obj(env)["name"] == "VM_EXPAND_MAX_GI" {
								info["expandMax"] = obj(env)["value"]
							}
						}
					}
				}

				item["installed"] = true
				item["ready"] = false
				st := obj(live["status"])
				if kind == "deployments" {
					item["desired"] = st["replicas"]
					item["readyReplicas"] = st["readyReplicas"]
					if n, ok := st["readyReplicas"].(float64); ok && n >= 1 {
						item["ready"] = true
					}
				}
				item["image"] = obj(arr(obj(obj(obj(live["spec"])["template"])["spec"])["containers"])[0])["image"]
			}
		}
		components = append(components, item)
	}
	info["components"] = components
	pullSecrets := []string{}
	for _, r := range monitorResources("", defaultClusterName) {
		if k := str(r.body["kind"]); k != "Deployment" && k != "DaemonSet" {
			continue
		}
		name := str(obj(r.body["metadata"])["name"])
		if raw, err := v.request(ctx, r.path+"/"+name, ""); err == nil {
			var live object
			if json.Unmarshal(raw, &live) == nil {
				pod := obj(obj(obj(obj(live["spec"])["template"])["spec"]))
				for _, ref := range arr(pod["imagePullSecrets"]) {
					if n := str(obj(ref)["name"]); n != "" {
						pullSecrets = appendUnique(pullSecrets, n)
					}
				}
			}
		}
		break
	}
	info["imagePullSecrets"] = pullSecrets
	return info, nil
}
