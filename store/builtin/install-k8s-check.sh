#!/bin/bash
set -e

# K8s 集群体检：只读。把「装中间件之前该确认的事」一次性列出来。
# 重点看 StorageClass —— 没有默认 SC 时 StatefulSet 的 PVC 会永久 Pending。

command -v kubectl &>/dev/null || { echo "未检测到 kubectl，请先执行「K8s · 安装客户端」模板"; exit 1; }
kubectl cluster-info &>/dev/null || { echo "kubectl 无法连接集群，请检查 kubeconfig"; exit 1; }

echo "===== 集群信息 ====="
kubectl cluster-info 2>/dev/null | sed 's/^/  /'

echo ""
echo "===== 版本 ====="
kubectl version -o json 2>/dev/null | sed -n 's/.*"gitVersion": *"\([^"]*\)".*/\1/p' | awk '{printf "  %s\n", $0}'

echo ""
echo "===== 节点 ====="
kubectl get nodes -o custom-columns='NAME:.metadata.name,STATUS:.status.conditions[-1].type,ROLE:.metadata.labels.node-role\.kubernetes\.io/control-plane,CPU:.status.allocatable.cpu,MEM:.status.allocatable.memory,KUBELET:.status.nodeInfo.kubeletVersion' 2>/dev/null || kubectl get nodes -o wide

echo ""
echo "===== StorageClass（PVC 依赖）====="
SC=$(kubectl get storageclass -o name 2>/dev/null | wc -l)
if [ "${SC}" -eq 0 ]; then
  echo "  ⚠ 没有任何 StorageClass：StatefulSet 的 PVC 会永久 Pending，请先安装本地盘/网络存储"
else
  kubectl get storageclass 2>/dev/null | sed 's/^/  /'
  DEF=$(kubectl get storageclass -o jsonpath='{range .items[*]}{.metadata.annotations.storageclass\.kubernetes\.io/is-default-class}{"\n"}{end}' 2>/dev/null | grep -c true || true)
  [ "${DEF}" -gt 0 ] || echo "  ⚠ 未标记默认 StorageClass：模板里需显式填 storage_class"
fi

echo ""
echo "===== Ingress / CNI ====="
kubectl get ingressclass 2>/dev/null | sed 's/^/  /' || echo "  无 IngressClass"
kubectl -n kube-system get pods 2>/dev/null | grep -Ei 'calico|flannel|cilium|weave|antrea|kube-proxy' | sed 's/^/  /' || echo "  未识别到 CNI 组件"

echo ""
echo "===== 已占用的 NodePort ====="
kubectl get svc -A -o jsonpath='{range .items[*]}{range .spec.ports[*]}{.nodePort}{" "}{end}{end}' 2>/dev/null \
  | tr ' ' '\n' | grep -E '^[0-9]+$' | sort -n | tr '\n' ' '
echo ""

echo ""
echo "===== 默认命名空间下的工作负载 ====="
kubectl get deploy,statefulset -A 2>/dev/null | head -20 | sed 's/^/  /'
