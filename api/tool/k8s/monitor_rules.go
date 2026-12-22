package k8s

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	rulesConfigMap     = "alert-rules"
	rulesConfigMapPath = "/api/v1/namespaces/" + monitorNS + "/configmaps/" + rulesConfigMap
	vmalertReloadPath  = "/api/v1/namespaces/" + monitorNS + "/services/http:vmalert:8080/proxy/-/reload"
)

type ruleMetric struct {
	Key                string  `json:"key"`
	Name               string  `json:"name"`
	Target             string  `json:"target"`
	Unit               string  `json:"unit"`
	Description        string  `json:"description"`
	Expression         string  `json:"-"`
	DefaultOperator    string  `json:"defaultOperator"`
	DefaultThreshold   float64 `json:"defaultThreshold"`
	DefaultFor         string  `json:"defaultFor"`
	DefaultSeverity    string  `json:"defaultSeverity"`
	DefaultDuration    string  `json:"defaultDuration"`
	DefaultName        string  `json:"defaultName"`
	DefaultAlertName   string  `json:"-"`
	DefaultID          string  `json:"-"`
	DefaultEnabled     bool    `json:"-"`
	DefaultDescription string  `json:"defaultDescription"`
}

type alertRule struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Target       string   `json:"target"`
	Mode         string   `json:"mode"`
	Metric       string   `json:"metric"`
	Scope        string   `json:"scope"`
	Namespace    string   `json:"namespace"`
	Node         string   `json:"node"`
	Workload     string   `json:"workload"`
	Operator     string   `json:"operator"`
	Threshold    *float64 `json:"threshold"`
	Unit         string   `json:"unit"`
	For          string   `json:"for"`
	Severity     string   `json:"severity"`
	Channels     []string `json:"channels"`
	SendResolved bool     `json:"sendResolved"`
	Enabled      bool     `json:"enabled"`
	Expr         string   `json:"expr"`
	Builtin      bool     `json:"builtin"`
	Source       string   `json:"source,omitempty"`
	UpdatedAt    string   `json:"updatedAt,omitempty"`
}

type rulesDocument struct {
	Version int         `json:"version"`
	Rules   []alertRule `json:"rules"`
}

func fsExprFilter() string {
	return `fstype!~"tmpfs|devtmpfs|overlay|squashfs|autofs|proc|procfs|sysfs|cgroup2?|mqueue|hugetlbfs|debugfs|tracefs|fusectl|pstore|configfs|rpc_pipefs|nsfs|binfmt_misc|securityfs|selinuxfs|fuse.*|ramfs|rootfs",device!~"loop.*|ram.*|sr.*|fd.*|zram.*",mountpoint!~"/run(/.*)?|/var/lib/(docker|containerd|kubelet|etcd)(/.*)?|/snap(/.*)?"`
}

func ruleMetricCatalog() []ruleMetric {
	node := `{{node}}`
	pod := `{{pod}}`
	ns := `{{namespace}}`
	net := `device!~"lo|veth.*|docker.*|br-.*|cali.*|cni.*|flannel.*|weave.*|tunl.*|kube-ipvs.*|virbr.*|vnet.*|tap.*|nlmon.*|dummy.*|ifb.*|vxlan.*|lxc.*"`
	fs := fsExprFilter()
	return []ruleMetric{
		{Key: "node-not-ready", DefaultID: "nodeready", DefaultAlertName: "NodeNotReady", Name: "节点未就绪", Target: "node", Unit: "", DefaultOperator: "<", DefaultThreshold: 1, DefaultFor: "2m", DefaultSeverity: "critical", DefaultDuration: "2 分钟", DefaultName: "节点 NotReady", DefaultEnabled: true, DefaultDescription: "节点 Ready 条件持续为假，请检查 kubelet、网络与节点资源。", Description: "节点 Ready 条件持续为假", Expression: `max by(node)(kube_node_status_condition{condition="Ready",status="true"` + node + `})`},
		{Key: "node-cpu-high", DefaultID: "nodecpu", DefaultAlertName: "NodeCPUHigh", Name: "节点 CPU 使用率过高", Target: "node", Unit: "%", DefaultOperator: ">", DefaultThreshold: 85, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "节点 CPU 使用率过高", DefaultEnabled: true, DefaultDescription: "节点 CPU 使用率持续偏高，请检查高占用容器与异常进程。", Expression: `100 * (1 - avg by(node)(rate(node_cpu_seconds_total{job="node-exporter",mode="idle"` + node + `}[2m])))`},
		{Key: "node-memory-high", DefaultID: "nodememory", DefaultAlertName: "NodeMemoryHigh", Name: "节点内存使用率过高", Target: "node", Unit: "%", DefaultOperator: ">", DefaultThreshold: 90, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "节点内存使用率过高", DefaultEnabled: true, DefaultDescription: "节点可用内存不足，请检查内存占用最高的工作负载。", Expression: `100 * (1 - max by(node)(node_memory_MemAvailable_bytes{job="node-exporter"` + node + `}) / max by(node)(node_memory_MemTotal_bytes{job="node-exporter"` + node + `}))`},
		{Key: "disk-usage-high", DefaultID: "diskusage", DefaultAlertName: "NodeDiskUsageHigh", Name: "磁盘容量不足", Target: "node", Unit: "%", DefaultOperator: ">", DefaultThreshold: 85, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "磁盘容量不足", DefaultEnabled: true, DefaultDescription: "节点文件系统使用率过高，请清理日志或扩容磁盘。", Expression: `100 * (1 - max by(node,device,mountpoint)(node_filesystem_avail_bytes{job="node-exporter",` + fs + node + `}) / max by(node,device,mountpoint)(node_filesystem_size_bytes{job="node-exporter",` + fs + node + `}))`},
		{Key: "inode-usage-high", DefaultID: "inodeusage", DefaultAlertName: "NodeInodeUsageHigh", Name: "inode 不足", Target: "node", Unit: "%", DefaultOperator: ">", DefaultThreshold: 85, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "磁盘 inode 使用率过高", DefaultEnabled: true, DefaultDescription: "节点文件系统 inode 使用率过高，请检查小文件数量。", Expression: `100 * (1 - max by(node,device,mountpoint)(node_filesystem_files_free{job="node-exporter",` + fs + node + `}) / max by(node,device,mountpoint)(node_filesystem_files{job="node-exporter",` + fs + node + `}))`},
		{Key: "pvc-usage-high", DefaultID: "pvcusage", DefaultAlertName: "PVCUsageHigh", Name: "PVC 使用率过高", Target: "pvc", Unit: "%", DefaultOperator: ">", DefaultThreshold: 85, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "PVC 使用率过高", DefaultEnabled: true, DefaultDescription: "持久卷声明使用率过高，请检查应用数据增长或扩容 PVC。", Expression: `100 * max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_used_bytes{persistentvolumeclaim!=""` + ns + `}) / max by(namespace,persistentvolumeclaim)(kubelet_volume_stats_capacity_bytes{persistentvolumeclaim!=""` + ns + `})`},
		{Key: "pod-pending-long", DefaultID: "podpending", DefaultAlertName: "PodPendingTooLong", Name: "Pod 长时间 Pending", Target: "pod", Unit: "", DefaultOperator: ">", DefaultThreshold: 0, DefaultFor: "10m", DefaultSeverity: "warning", DefaultDuration: "10 分钟", DefaultName: "Pod 长时间 Pending", DefaultEnabled: true, DefaultDescription: "Pod 长时间处于 Pending 状态，请检查调度约束与节点资源。", Expression: `max by(namespace,pod)(kube_pod_status_phase{phase="Pending"` + ns + pod + `})`},
		{Key: "pod-failed", DefaultID: "podfailed", DefaultAlertName: "PodFailed", Name: "Pod Failed", Target: "pod", Unit: "", DefaultOperator: ">", DefaultThreshold: 0, DefaultFor: "1m", DefaultSeverity: "critical", DefaultDuration: "1 分钟", DefaultName: "Pod 处于 Failed 状态", DefaultEnabled: true, DefaultDescription: "Pod 已失败退出，请查看容器日志与退出原因。", Expression: `max by(namespace,pod)(kube_pod_status_phase{phase="Failed"` + ns + pod + `})`},
		{Key: "crashloopbackoff", DefaultID: "crashloop", DefaultAlertName: "PodCrashLoopBackOff", Name: "CrashLoopBackOff", Target: "pod", Unit: "", DefaultOperator: ">", DefaultThreshold: 0, DefaultFor: "1m", DefaultSeverity: "critical", DefaultDuration: "1 分钟", DefaultName: "容器处于 CrashLoopBackOff", DefaultEnabled: true, DefaultDescription: "容器反复崩溃重启，请查看上次退出日志。", Expression: `max by(namespace,pod,container)(kube_pod_container_status_waiting_reason{reason="CrashLoopBackOff"` + ns + pod + `})`},
		{Key: "imagepullbackoff", DefaultID: "imagepull", DefaultAlertName: "PodImagePullBackOff", Name: "ImagePullBackOff", Target: "pod", Unit: "", DefaultOperator: ">", DefaultThreshold: 0, DefaultFor: "2m", DefaultSeverity: "warning", DefaultDuration: "2 分钟", DefaultName: "镜像拉取失败", DefaultEnabled: true, DefaultDescription: "镜像拉取失败，请检查镜像地址、仓库凭据与网络。", Expression: `max by(namespace,pod,container)(kube_pod_container_status_waiting_reason{reason="ImagePullBackOff"` + ns + pod + `})`},
		{Key: "container-restarts", DefaultID: "restarts", DefaultAlertName: "ContainerRestartFrequently", Name: "容器频繁重启", Target: "pod", Unit: "次/小时", DefaultOperator: ">", DefaultThreshold: 5, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "容器频繁重启", DefaultEnabled: true, DefaultDescription: "近 1 小时容器重启次数过多，请排查应用或节点问题。", Expression: `sum by(namespace,pod)(increase(kube_pod_container_status_restarts_total` + `{` + strings.TrimPrefix(ns+pod, "") + `}[1h]))`},
		{Key: "oomkilled", DefaultID: "oomkilled", DefaultAlertName: "ContainerOOMKilled", Name: "OOMKilled", Target: "pod", Unit: "", DefaultOperator: ">", DefaultThreshold: 0, DefaultFor: "0s", DefaultSeverity: "critical", DefaultDuration: "立即", DefaultName: "容器因 OOM 被终止", DefaultEnabled: true, DefaultDescription: "容器因内存不足被内核终止，请检查内存 Limit 与实际用量。", Expression: `max by(namespace,pod,container)(kube_pod_container_status_last_terminated_reason{reason="OOMKilled"` + ns + pod + `})`},
		{Key: "deployment-unavailable", DefaultID: "deployunavail", DefaultAlertName: "DeploymentUnavailable", Name: "Deployment 可用副本不足", Target: "workload", Unit: "个", DefaultOperator: ">", DefaultThreshold: 0, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "Deployment 可用副本不足", DefaultEnabled: true, DefaultDescription: "Deployment 可用副本数低于期望副本数。", Expression: `(max by(namespace,deployment)(kube_deployment_spec_replicas` + `{` + ns + `}) - max by(namespace,deployment)(kube_deployment_status_replicas_available` + `{` + ns + `})) and (max by(namespace,deployment)(kube_deployment_spec_replicas` + `{` + ns + `}) > 0)`},
		{Key: "statefulset-not-ready", DefaultID: "stsnotready", DefaultAlertName: "StatefulSetNotReady", Name: "StatefulSet 副本异常", Target: "workload", Unit: "个", DefaultOperator: ">", DefaultThreshold: 0, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "StatefulSet 副本未就绪", DefaultEnabled: true, DefaultDescription: "StatefulSet 就绪副本数低于期望副本数。", Expression: `(max by(namespace,statefulset)(kube_statefulset_replicas` + `{` + ns + `}) - max by(namespace,statefulset)(kube_statefulset_status_replicas_ready` + `{` + ns + `})) and (max by(namespace,statefulset)(kube_statefulset_replicas` + `{` + ns + `}) > 0)`},
		{Key: "daemonset-not-ready", DefaultID: "dsnotready", DefaultAlertName: "DaemonSetNotReady", Name: "DaemonSet 就绪异常", Target: "workload", Unit: "个", DefaultOperator: ">", DefaultThreshold: 0, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "DaemonSet 副本未就绪", DefaultEnabled: true, DefaultDescription: "DaemonSet 就绪副本低于期望数，或存在错误调度。", Expression: `(max by(namespace,daemonset)(kube_daemonset_status_desired_number_scheduled` + `{` + ns + `}) - max by(namespace,daemonset)(kube_daemonset_status_number_ready` + `{` + ns + `})) and (max by(namespace,daemonset)(kube_daemonset_status_desired_number_scheduled` + `{` + ns + `}) > 0)`},
		{Key: "cpu-overcommit", DefaultID: "cpuovercommit", DefaultAlertName: "ClusterCPUOvercommit", Name: "CPU 超分", Target: "cluster", Unit: "%", DefaultOperator: ">", DefaultThreshold: 100, DefaultFor: "10m", DefaultSeverity: "warning", DefaultDuration: "10 分钟", DefaultName: "集群 CPU 超分", DefaultEnabled: true, DefaultDescription: "CPU Requests 超过可分配容量，请核对调度余量。", Expression: `100 * sum(kube_pod_container_resource_requests{resource="cpu"} and on(namespace,pod) kube_pod_status_phase{phase=~"Running|Pending"}) / sum(kube_node_status_allocatable{resource="cpu"})`},
		{Key: "memory-overcommit", DefaultID: "memoryovercommit", DefaultAlertName: "ClusterMemoryOvercommit", Name: "内存超分", Target: "cluster", Unit: "%", DefaultOperator: ">", DefaultThreshold: 100, DefaultFor: "10m", DefaultSeverity: "warning", DefaultDuration: "10 分钟", DefaultName: "集群内存超分", DefaultEnabled: true, DefaultDescription: "内存 Requests 超过可分配容量，请核对调度余量。", Expression: `100 * sum(kube_pod_container_resource_requests{resource="memory"} and on(namespace,pod) kube_pod_status_phase{phase=~"Running|Pending"}) / sum(kube_node_status_allocatable{resource="memory"})`},
		{Key: "network-error-rate", DefaultID: "neterror", DefaultAlertName: "NodeNetworkErrorRateHigh", Name: "网络错误率过高", Target: "node", Unit: "%", DefaultOperator: ">", DefaultThreshold: 1, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "节点网络错误率过高", DefaultEnabled: true, DefaultDescription: "节点物理网卡错误或丢包率偏高，请检查链路与网卡状态。", Expression: `100 * sum by(node)(rate(node_network_receive_errs_total{job="node-exporter",` + net + node + `}[5m]) + rate(node_network_transmit_errs_total{job="node-exporter",` + net + node + `}[5m])) / clamp_min(sum by(node)(rate(node_network_receive_packets_total{job="node-exporter",` + net + node + `}[5m]) + rate(node_network_transmit_packets_total{job="node-exporter",` + net + node + `}[5m])), 1)`},
		{Key: "target-down", DefaultID: "targetdown", DefaultAlertName: "ScrapeTargetDown", Name: "采集目标离线", Target: "component", Unit: "", DefaultOperator: "<", DefaultThreshold: 1, DefaultFor: "2m", DefaultSeverity: "critical", DefaultDuration: "2 分钟", DefaultName: "采集目标离线", DefaultEnabled: true, DefaultDescription: "vmagent 目标抓取失败，请检查目标 Pod 与抓取配置。", Expression: `max by(job,instance)(up)`},
		{Key: "vmagent-write-error", DefaultID: "vmagentwrite", DefaultAlertName: "VMAgentWriteError", Name: "vmagent 写入异常", Target: "component", Unit: "次/5分钟", DefaultOperator: ">", DefaultThreshold: 0, DefaultFor: "2m", DefaultSeverity: "warning", DefaultDuration: "2 分钟", DefaultName: "vmagent 远程写入异常", DefaultEnabled: true, DefaultDescription: "vmagent 写入 VictoriaMetrics 出现重试，请检查存储与网络。", Expression: `increase(vmagent_remotewrite_retries_count_total{job="vmagent"}[5m])`},
		{Key: "vm-storage-high", DefaultID: "vmstorage", DefaultAlertName: "VMStorageCapacityHigh", Name: "VictoriaMetrics 存储容量不足", Target: "pvc", Unit: "%", DefaultOperator: ">", DefaultThreshold: 80, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "VictoriaMetrics 存储容量不足", DefaultEnabled: true, DefaultDescription: "vm-data 卷使用率过高，请清理过期数据或扩容。", Expression: `100 * max(kubelet_volume_stats_used_bytes{namespace="infra-ops-addons",persistentvolumeclaim="vm-data"}) / max(kubelet_volume_stats_capacity_bytes{namespace="infra-ops-addons",persistentvolumeclaim="vm-data"})`},
		{Key: "kubelet-cert-expiring", DefaultID: "certexpiring", DefaultAlertName: "KubeletCertExpiring", Name: "kubelet 证书即将过期", Target: "node", Unit: "天", DefaultOperator: "<", DefaultThreshold: 30, DefaultFor: "5m", DefaultSeverity: "warning", DefaultDuration: "5 分钟", DefaultName: "kubelet 服务证书即将过期", DefaultEnabled: true, DefaultDescription: "节点 kubelet 10250 证书将在 30 天内过期，请安排续签。", Expression: `(kubelet_cert_expiry_timestamp_seconds` + `{node!=""` + node + `} - time()) / 86400`},
		{Key: "kubelet-cert-expired", DefaultID: "certexpired", DefaultAlertName: "KubeletCertExpired", Name: "kubelet 证书已过期", Target: "node", Unit: "秒", DefaultOperator: "<", DefaultThreshold: 0, DefaultFor: "1m", DefaultSeverity: "critical", DefaultDuration: "1 分钟", DefaultName: "kubelet 服务证书已过期", DefaultEnabled: true, DefaultDescription: "节点 kubelet 10250 证书已过期，cAdvisor 指标采集会失败。", Expression: `kubelet_cert_expiry_timestamp_seconds{node!=""` + node + `} - time()`},
	}
}

func defaultAlertRules() []alertRule {
	catalog := ruleMetricCatalog()
	rules := make([]alertRule, 0, len(catalog))
	for _, metric := range catalog {
		threshold := metric.DefaultThreshold
		rules = append(rules, alertRule{
			ID: metric.DefaultID, Name: metric.DefaultName, Description: metric.DefaultDescription,
			Target: metric.Target, Mode: "visual", Metric: metric.Key, Scope: "cluster",
			Operator: metric.DefaultOperator, Threshold: &threshold, Unit: metric.Unit,
			For: metric.DefaultFor, Severity: metric.DefaultSeverity, Channels: []string{},
			SendResolved: true, Enabled: metric.DefaultEnabled, Builtin: true,
			Expr: metric.Expression, // 表达式模板由 buildRuleExpr 重新生成
		})
	}
	// 初始化时保存生成后的表达式，便于界面展示。
	for i := range rules {
		if expr, err := buildRuleExpr(&rules[i]); err == nil {
			rules[i].Expr = expr
		}
	}
	return rules
}

func ruleMetricByKey(key string) (ruleMetric, bool) {
	for _, metric := range ruleMetricCatalog() {
		if metric.Key == key {
			return metric, true
		}
	}
	return ruleMetric{}, false
}

func validRuleName(name string) bool {
	if len(name) == 0 || len(name) > 80 {
		return false
	}
	for _, r := range name {
		if r < 0x20 {
			return false
		}
	}
	return true
}

var ruleIDPattern = func(s string) bool {
	if len(s) == 0 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func newRuleID() string {
	buf := make([]byte, 5)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("r%d", time.Now().UnixNano())
	}
	return "r" + hex.EncodeToString(buf)
}

func quoteFilter(extra string) string {
	if extra == "" {
		return ""
	}
	return "," + extra
}

// buildRuleBaseExpr 生成可视化指标的基础查询表达式（不含比较运算符与阈值）。
func buildRuleBaseExpr(rule *alertRule) (string, error) {
	metric, ok := ruleMetricByKey(rule.Metric)
	if !ok {
		return "", errors.New("请选择有效的监控指标")
	}
	scope := rule.Scope
	if scope == "" {
		scope = "cluster"
	}
	nsFilter, nodeFilter, podFilter := "", "", ""
	switch scope {
	case "cluster":
	case "namespace":
		if !valid.MatchString(strings.TrimSpace(rule.Namespace)) {
			return "", errors.New("请选择有效的命名空间")
		}
		nsFilter = `namespace=` + strconv.Quote(strings.TrimSpace(rule.Namespace))
	case "node":
		if !valid.MatchString(strings.TrimSpace(rule.Node)) {
			return "", errors.New("请选择有效的节点")
		}
		nodeFilter = `node=` + strconv.Quote(strings.TrimSpace(rule.Node))
	case "workload":
		if rule.Namespace != "" && !valid.MatchString(strings.TrimSpace(rule.Namespace)) {
			return "", errors.New("请选择有效的命名空间")
		}
		if strings.TrimSpace(rule.Workload) == "" || len(rule.Workload) > 80 {
			return "", errors.New("请填写工作负载名称")
		}
		if rule.Namespace != "" {
			nsFilter = `namespace=` + strconv.Quote(strings.TrimSpace(rule.Namespace))
		}
		podFilter = `pod=~` + strconv.Quote("^"+escapeRegex(strings.TrimSpace(rule.Workload))+".*")
	default:
		return "", errors.New("作用范围无效")
	}
	expr := metric.Expression
	expr = strings.ReplaceAll(expr, "{{namespace}}", quoteFilter(nsFilter))
	expr = strings.ReplaceAll(expr, "{{node}}", quoteFilter(nodeFilter))
	expr = strings.ReplaceAll(expr, "{{pod}}", quoteFilter(podFilter))
	if strings.Contains(expr, "{{") {
		return "", errors.New("指标模板不支持所选作用范围")
	}
	return strings.ReplaceAll(expr, "{,", "{"), nil
}

// buildRuleExpr 根据可视化规则字段生成 MetricsQL，同时支持高级模式自定义表达式。
func buildRuleExpr(rule *alertRule) (string, error) {
	if rule.Mode == "expr" {
		expr := strings.TrimSpace(rule.Expr)
		if expr == "" {
			return "", errors.New("请填写自定义 PromQL/MetricsQL 表达式")
		}
		if len(expr) > 4096 || strings.Contains(expr, "\x00") {
			return "", errors.New("表达式过长或包含非法字符")
		}
		return expr, nil
	}
	expr, err := buildRuleBaseExpr(rule)
	if err != nil {
		return "", err
	}
	if rule.Operator == "" || rule.Threshold == nil || math.IsNaN(*rule.Threshold) || math.IsInf(*rule.Threshold, 0) {
		return "", errors.New("请填写有效的比较运算符与阈值")
	}
	switch rule.Operator {
	case ">", ">=", "<", "<=", "==", "!=":
	default:
		return "", errors.New("比较运算符无效")
	}
	return fmt.Sprintf("(%s) %s %s", expr, rule.Operator, strconv.FormatFloat(*rule.Threshold, 'f', -1, 64)), nil
}

func escapeRegex(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.+*?()|[]{}^$`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func normalizeRule(rule *alertRule, generateID bool) error {
	rule.Name = strings.TrimSpace(rule.Name)
	rule.Description = strings.TrimSpace(rule.Description)
	rule.Mode = strings.TrimSpace(rule.Mode)
	if rule.Mode == "" {
		rule.Mode = "visual"
	}
	if rule.Mode != "visual" && rule.Mode != "expr" {
		return errors.New("规则模式无效")
	}
	if !validRuleName(rule.Name) {
		return errors.New("请填写规则名称（不超过 80 个字符）")
	}
	if rule.ID == "" && generateID {
		rule.ID = newRuleID()
	}
	if !ruleIDPattern(rule.ID) {
		return errors.New("规则标识无效")
	}
	if rule.Target == "" {
		rule.Target = "cluster"
	}
	switch rule.Target {
	case "node", "pod", "pvc", "workload", "cluster", "component":
	default:
		return errors.New("监控对象无效")
	}
	switch rule.Severity {
	case "critical", "warning", "info":
	default:
		return errors.New("告警等级只能是 critical、warning 或 info")
	}
	if rule.For == "" {
		rule.For = "0s"
	}
	duration, err := parseRuleDuration(rule.For)
	if err != nil {
		return err
	}
	if duration > 24*time.Hour {
		return errors.New("持续时间不能超过 24 小时")
	}
	rule.For = formatRuleDuration(duration)
	if rule.Scope == "" {
		rule.Scope = "cluster"
	}
	if rule.Mode == "visual" {
		if rule.Threshold == nil {
			return errors.New("请填写告警阈值")
		}
		if math.IsNaN(*rule.Threshold) || math.IsInf(*rule.Threshold, 0) {
			return errors.New("阈值必须是有限数字")
		}
	} else if rule.Threshold != nil && (math.IsNaN(*rule.Threshold) || math.IsInf(*rule.Threshold, 0)) {
		return errors.New("阈值必须是有限数字")
	}
	if rule.Mode == "visual" && rule.Scope == "" {
		rule.Scope = "cluster"
	}
	if rule.Channels == nil {
		rule.Channels = []string{}
	}
	if rule.Unit == "" && rule.Mode == "visual" {
		if metric, ok := ruleMetricByKey(rule.Metric); ok {
			rule.Unit = metric.Unit
		}
	}
	if len(rule.Channels) > 20 {
		return errors.New("关联通知渠道过多")
	}
	for _, id := range rule.Channels {
		if !ruleIDPattern(strings.TrimSpace(id)) {
			return errors.New("通知渠道标识无效")
		}
	}
	expr, err := buildRuleExpr(rule)
	if err != nil {
		return err
	}
	rule.Expr = expr
	rule.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return nil
}

func parseRuleDuration(text string) (time.Duration, error) {
	text = strings.TrimSpace(text)
	if text == "" || text == "0" || text == "0s" {
		return 0, nil
	}
	d, err := time.ParseDuration(text)
	if err != nil || d < 0 {
		return 0, errors.New("持续时间格式无效，例如 5m、1h")
	}
	return d, nil
}

func formatRuleDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	if d%time.Hour == 0 {
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	if d%time.Minute == 0 {
		return strconv.Itoa(int(d/time.Minute)) + "m"
	}
	return strconv.Itoa(int(d/time.Second)) + "s"
}

func alertNameFor(rule alertRule) string {
	if rule.Builtin {
		if metric, ok := ruleMetricByKey(rule.Metric); ok && metric.DefaultAlertName != "" && metric.DefaultID == rule.ID {
			return metric.DefaultAlertName
		}
	}
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, rule.ID)
	return "InfraOps_" + safe
}

func defaultSummaryTemplate(rule alertRule) string {
	switch rule.Target {
	case "node":
		return rule.Name + " · 节点 {{ $labels.node }}"
	case "pod":
		return rule.Name + " · {{ $labels.namespace }}/{{ $labels.pod }}"
	case "pvc":
		return rule.Name + " · {{ $labels.namespace }}/{{ $labels.persistentvolumeclaim }}"
	case "workload":
		if rule.Mode == "visual" {
			if metric, ok := ruleMetricByKey(rule.Metric); ok {
				switch metric.Key {
				case "deployment-unavailable":
					return rule.Name + " · {{ $labels.namespace }}/{{ $labels.deployment }}"
				case "statefulset-not-ready":
					return rule.Name + " · {{ $labels.namespace }}/{{ $labels.statefulset }}"
				case "daemonset-not-ready":
					return rule.Name + " · {{ $labels.namespace }}/{{ $labels.daemonset }}"
				}
			}
		}
		return rule.Name
	case "component":
		return rule.Name + " · {{ $labels.job }} {{ $labels.instance }}"
	default:
		return rule.Name
	}
}

func ruleThresholdText(rule alertRule) string {
	if rule.Threshold == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s%s", rule.Operator, strconv.FormatFloat(*rule.Threshold, 'f', -1, 64), rule.Unit))
}

func generateRulesYAML(rules []alertRule) (string, error) {
	type vmalertRule struct {
		Alert       string            `yaml:"alert"`
		Expr        string            `yaml:"expr"`
		For         string            `yaml:"for,omitempty"`
		Labels      map[string]string `yaml:"labels,omitempty"`
		Annotations map[string]string `yaml:"annotations,omitempty"`
	}
	type vmalertGroup struct {
		Name     string        `yaml:"name"`
		Interval string        `yaml:"interval"`
		Rules    []vmalertRule `yaml:"rules"`
	}
	type vmalertFile struct {
		Groups []vmalertGroup `yaml:"groups"`
	}
	file := vmalertFile{Groups: []vmalertGroup{{Name: "infra-ops-monitor", Interval: "30s", Rules: []vmalertRule{}}}}
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		expr, err := buildRuleExpr(&rule)
		if err != nil {
			return "", fmt.Errorf("规则「%s」表达式无效：%w", rule.Name, err)
		}
		if rule.For != "" && rule.For != "0s" {
			if _, err := parseRuleDuration(rule.For); err != nil {
				return "", fmt.Errorf("规则「%s」%w", rule.Name, err)
			}
		}
		labels := map[string]string{
			"severity":  rule.Severity,
			"rule_id":   rule.ID,
			"rule_name": rule.Name,
		}
		if len(rule.Channels) > 0 {
			labels["channel_ids"] = strings.Join(rule.Channels, ",")
		}
		description := rule.Description
		if description == "" {
			description = "当前值 {{ $value }}，阈值 " + ruleThresholdText(rule)
		}
		item := vmalertRule{
			Alert:  alertNameFor(rule),
			Expr:   expr,
			Labels: labels,
			Annotations: map[string]string{
				"summary":     defaultSummaryTemplate(rule),
				"description": description,
				"value":       "{{ $value }}",
				"threshold":   ruleThresholdText(rule),
				"duration":    rule.For,
				"target":      rule.Target,
			},
		}
		if rule.For != "" && rule.For != "0s" {
			item.For = rule.For
		}
		file.Groups[0].Rules = append(file.Groups[0].Rules, item)
	}
	b, err := yaml.Marshal(file)
	if err != nil {
		return "", errors.New("生成告警规则配置失败")
	}
	return string(b), nil
}

func (v connection) loadRules(ctx context.Context) ([]alertRule, bool, error) {
	raw, err := v.request(ctx, rulesConfigMapPath, "")
	if errors.Is(err, apiStatus(404)) {
		return defaultAlertRules(), false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("读取告警规则配置失败：%w", err)
	}
	var cm struct {
		Data map[string]string
	}
	if json.Unmarshal(raw, &cm) != nil {
		return nil, false, errors.New("告警规则配置响应无效")
	}
	model := cm.Data["model.json"]
	if strings.TrimSpace(model) == "" {
		return defaultAlertRules(), true, nil
	}
	var doc rulesDocument
	if json.Unmarshal([]byte(model), &doc) != nil {
		return nil, true, errors.New("告警规则配置已损坏，请检查 ConfigMap alert-rules 的 model.json")
	}
	if doc.Rules == nil {
		doc.Rules = []alertRule{}
	}
	sort.SliceStable(doc.Rules, func(i, j int) bool {
		ai, aj := doc.Rules[i].Builtin, doc.Rules[j].Builtin
		if ai != aj {
			return ai
		}
		return doc.Rules[i].Name < doc.Rules[j].Name
	})
	return doc.Rules, true, nil
}

func (v connection) saveRules(ctx context.Context, rules []alertRule) ([]alertRule, string, error) {
	seen := map[string]bool{}
	for i := range rules {
		if rules[i].ID == "" {
			rules[i].ID = newRuleID()
		}
		if seen[rules[i].ID] {
			return nil, "", fmt.Errorf("规则标识重复：%s", rules[i].ID)
		}
		seen[rules[i].ID] = true
		if err := normalizeRule(&rules[i], false); err != nil {
			return nil, "", fmt.Errorf("规则「%s」校验失败：%w", rules[i].Name, err)
		}
	}
	rulesYAML, err := generateRulesYAML(rules)
	if err != nil {
		return nil, "", err
	}
	doc := rulesDocument{Version: 1, Rules: rules}
	model, _ := json.Marshal(doc)
	raw, err := v.request(ctx, rulesConfigMapPath, "")
	var existing object
	if err == nil && json.Unmarshal(raw, &existing) == nil {
		meta := obj(existing["metadata"])
		body := object{
			"metadata": object{"resourceVersion": meta["resourceVersion"]},
			"data":     object{"model.json": string(model), "rules.yml": rulesYAML},
		}
		if _, err := v.request(ctx, rulesConfigMapPath, mustJSON(body)); err != nil {
			return nil, "", fmt.Errorf("保存告警规则失败：%w", err)
		}
		return rules, v.reloadVMAlert(ctx), nil
	}
	if err != nil && !errors.Is(err, apiStatus(404)) {
		return nil, "", fmt.Errorf("读取告警规则配置失败：%w", err)
	}
	body := object{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": object{
			"name": rulesConfigMap, "namespace": monitorNS,
			"labels": object{"app.kubernetes.io/managed-by": "infra-ops", "app.kubernetes.io/part-of": "infra-ops-monitor"},
		},
		"data": object{"model.json": string(model), "rules.yml": rulesYAML},
	}
	if _, err := v.requestMethod(ctx, "POST", "/api/v1/namespaces/"+monitorNS+"/configmaps", mustJSON(body)); err != nil {
		return nil, "", fmt.Errorf("创建告警规则配置失败：%w", err)
	}
	return rules, v.reloadVMAlert(ctx), nil
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (v connection) reloadVMAlert(ctx context.Context) string {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stream, err := v.openMethod(reqCtx, "POST", vmalertReloadPath, "")
	if err != nil {
		if errors.Is(err, apiStatus(404)) {
			return "规则已保存，但未检测到 vmalert 重载接口（可能是旧版套件），请升级监控套件使规则生效"
		}
		return "规则已保存，但 vmalert 重载失败：" + err.Error()
	}
	stream.Close()
	return ""
}

type rulePreview struct {
	Expr      string   `json:"expr"`
	Count     int      `json:"count"`
	Truncated bool     `json:"truncated"`
	Series    []object `json:"series"`
	Warnings  []string `json:"warnings"`
}

func (v connection) previewRule(ctx context.Context, proxy string, rule alertRule) (rulePreview, error) {
	if rule.Mode == "" {
		rule.Mode = "visual"
	}
	if rule.Mode == "visual" {
		if _, ok := ruleMetricByKey(rule.Metric); !ok {
			return rulePreview{}, errors.New("请选择有效的监控指标")
		}
		if rule.Scope == "" {
			rule.Scope = "cluster"
		}
		if rule.Operator == "" {
			rule.Operator = ">"
		}
		if rule.Threshold == nil {
			zero := 0.0
			rule.Threshold = &zero
		}
	}
	expr, err := buildRuleExpr(&rule)
	if err != nil {
		return rulePreview{}, err
	}
	if len(expr) > 4096 {
		return rulePreview{}, errors.New("表达式过长")
	}
	points, err := v.vmInstant(ctx, proxy, expr)
	if err != nil {
		return rulePreview{}, fmt.Errorf("表达式校验失败：%w", err)
	}
	out := rulePreview{Expr: expr, Series: []object{}}
	unit := rule.Unit
	if unit == "" {
		if metric, ok := ruleMetricByKey(rule.Metric); ok {
			unit = metric.Unit
		}
	}
	for _, p := range points {
		if !p.Valid {
			continue
		}
		out.Count++
		if len(out.Series) >= 50 {
			out.Truncated = true
			continue
		}
		labels := map[string]string{}
		for k, val := range p.Metric {
			if k != "__name__" {
				labels[k] = val
			}
		}
		out.Series = append(out.Series, object{
			"labels":  labels,
			"value":   p.Value,
			"display": formatPreviewValue(p.Value, unit),
			"object":  previewObjectName(p.Metric),
		})
	}
	return out, nil
}

func formatPreviewValue(value float64, unit string) string {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return "—"
	}
	abs := math.Abs(value)
	switch {
	case unit == "B/s":
		return formatRate(value)
	case unit == "%":
		return strconv.FormatFloat(value, 'f', 1, 64) + "%"
	case abs >= 1024*1024*1024:
		return strconv.FormatFloat(value/1024/1024/1024, 'f', 2, 64) + " GB"
	case abs >= 1024*1024:
		return strconv.FormatFloat(value/1024/1024, 'f', 2, 64) + " MB"
	case abs >= 1024:
		return strconv.FormatFloat(value/1024, 'f', 2, 64) + " KB"
	case abs >= 1 || abs == 0:
		return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(value, 'f', 2, 64), "0"), ".") + unit
	default:
		return strconv.FormatFloat(value, 'f', 4, 64) + unit
	}
}

func previewObjectName(metric map[string]string) string {
	if metric["pod"] != "" {
		if metric["container"] != "" {
			return metric["namespace"] + "/" + metric["pod"] + "/" + metric["container"]
		}
		return metric["namespace"] + "/" + metric["pod"]
	}
	if metric["persistentvolumeclaim"] != "" {
		return metric["namespace"] + "/" + metric["persistentvolumeclaim"]
	}
	if metric["deployment"] != "" {
		return metric["namespace"] + "/" + metric["deployment"]
	}
	if metric["statefulset"] != "" {
		return metric["namespace"] + "/" + metric["statefulset"]
	}
	if metric["daemonset"] != "" {
		return metric["namespace"] + "/" + metric["daemonset"]
	}
	if metric["node"] != "" {
		if metric["mountpoint"] != "" {
			return metric["node"] + " " + metric["mountpoint"]
		}
		return metric["node"]
	}
	if metric["job"] != "" {
		if metric["instance"] != "" {
			return metric["job"] + " / " + metric["instance"]
		}
		return metric["job"]
	}
	if metric["namespace"] != "" {
		return metric["namespace"]
	}
	return "集群"
}
