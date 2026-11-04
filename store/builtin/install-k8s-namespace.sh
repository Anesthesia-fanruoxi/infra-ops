#!/bin/bash
set -e

# K8s 命名空间准备：建 ns（幂等）+ 可选私有仓库 imagePullSecret。
# 部署模板本身也会自动建 ns，这个模板用于「先把环境铺好」的场景：
# 私有镜像仓库的拉取凭据必须在 Pod 创建前就位，否则 ImagePullBackOff。

NS="{{namespace}}"
ROOT_DIR="{{root_dir}}"
REG_SERVER="{{registry_server}}"
REG_USER="{{registry_username}}"
REG_PASS="{{registry_password}}"

command -v kubectl &>/dev/null || { echo "未检测到 kubectl，请先执行「K8s · 安装客户端」模板"; exit 1; }
kubectl cluster-info &>/dev/null || { echo "kubectl 无法连接集群，请检查 kubeconfig"; exit 1; }

echo "创建命名空间: ${NS}（已存在则复用）"
kubectl create namespace "${NS}" --dry-run=client -o yaml | kubectl apply -f -

if [ -n "${ROOT_DIR}" ]; then
  mkdir -p "${ROOT_DIR}/${NS}"
  echo "目录已就绪: ${ROOT_DIR}/${NS}"
fi

if [ -n "${REG_SERVER}" ]; then
  if [ -z "${REG_USER}" ] || [ -z "${REG_PASS}" ]; then
    echo "填了镜像仓库地址但缺少账号/密码，跳过 imagePullSecret 创建"; exit 1
  fi
  echo "创建/更新镜像拉取凭据: ${REG_SERVER}"
  kubectl -n "${NS}" create secret docker-registry regcred \
    --docker-server="${REG_SERVER}" \
    --docker-username="${REG_USER}" \
    --docker-password="${REG_PASS}" \
    --dry-run=client -o yaml | kubectl apply -f -

  # 挂到 default ServiceAccount 上，命名空间内所有 Pod 默认生效
  kubectl -n "${NS}" patch serviceaccount default \
    -p '{"imagePullSecrets":[{"name":"regcred"}]}' 2>/dev/null \
    && echo "已挂到 default ServiceAccount（新 Pod 自动生效）" \
    || echo "警告：未能 patch default ServiceAccount，请在 manifest 里显式声明 imagePullSecrets"
else
  echo "未填写镜像仓库地址，跳过 imagePullSecret"
fi

echo ""
echo "===== 命名空间状态 ====="
kubectl get ns "${NS}" | sed 's/^/  /'
kubectl -n "${NS}" get secret,serviceaccount 2>/dev/null | sed 's/^/  /'
