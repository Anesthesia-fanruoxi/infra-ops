#!/bin/bash
set -e

# K8s 客户端：装 kubectl 并对齐 kubeconfig。
# 目标机是控制面节点时通常已有 /etc/kubernetes/admin.conf；外部集群需自行放好 kubeconfig。

VERSION="{{version}}"
INSTALL_DIR="{{install_dir}}"
KC_INPUT="{{kubeconfig}}"

# ==== 探测 kubeconfig ====
KC="${KC_INPUT}"
if [ -z "${KC}" ]; then
  for f in /etc/kubernetes/admin.conf "${HOME}/.kube/config" /root/.kube/config; do
    if [ -f "${f}" ]; then KC="${f}"; break; fi
  done
fi

if [ -z "${KC}" ]; then
  echo "警告: 未找到 kubeconfig（/etc/kubernetes/admin.conf、~/.kube/config），kubectl 装好后需手动配置"
else
  echo "使用 kubeconfig: ${KC}"
  mkdir -p "${HOME}/.kube"
  # 标准位置已有配置则不覆盖；否则拷一份到 ~/.kube/config，后续 kubectl 免 --kubeconfig
  if [ ! -f "${HOME}/.kube/config" ] && [ "${KC}" != "${HOME}/.kube/config" ]; then
    cp "${KC}" "${HOME}/.kube/config"
    chmod 600 "${HOME}/.kube/config"
    echo "已复制到 ${HOME}/.kube/config"
  fi
fi

# ==== 已安装则比对版本 ====
if command -v kubectl &>/dev/null; then
  CUR=$(kubectl version --client -o json 2>/dev/null | sed -n 's/.*"gitVersion": *"v\{0,1\}\([0-9][0-9.]*\)".*/\1/p' | head -1 || true)
  echo "检测到已安装 kubectl: ${CUR:-unknown}"
  if [ -n "${VERSION}" ] && [ -n "${CUR}" ] && [ "${CUR}" != "${VERSION}" ]; then
    CUR_MINOR=$(echo "${CUR}" | cut -d. -f2)
    NEW_MINOR=$(echo "${VERSION}" | cut -d. -f2)
    if [ "${CUR_MINOR}" = "${NEW_MINOR}" ]; then
      echo "主次版本一致（${CUR} vs ${VERSION}），跳过安装"
      exit 0
    fi
    echo "版本不同，继续安装 ${VERSION}"
  else
    echo "跳过安装"
    exit 0
  fi
fi

# ==== 确定目标版本 ====
if [ -z "${VERSION}" ]; then
  if command -v kubectl &>/dev/null; then
    VERSION=$(kubectl version -o json 2>/dev/null | sed -n 's/.*"gitVersion": *"v\([0-9][0-9.]*\)".*/\1/p' | tail -1)
  fi
fi
if [ -z "${VERSION}" ]; then
  echo "无法自动探测集群版本，请在上方填写 kubectl 版本（如 1.29.0）"; exit 1
fi
VERSION="${VERSION#v}"

# ==== 架构 ====
ARCH=$(uname -m)
case "${ARCH}" in
  x86_64) KARCH="amd64" ;;
  aarch64|arm64) KARCH="arm64" ;;
  *) echo "不支持的架构: ${ARCH}"; exit 1 ;;
esac

# ==== 下载（官方源优先，阿里云镜像兜底） ====
TMP=/tmp/kubectl_install
mkdir -p "${TMP}"
cd "${TMP}"
rm -f kubectl

URL_OFFICIAL="https://dl.k8s.io/release/v${VERSION}/bin/linux/${KARCH}/kubectl"
URL_ALIYUN="https://mirrors.aliyun.com/kubernetes-release/release/v${VERSION}/bin/linux/${KARCH}/kubectl"

FETCH=""
if command -v curl &>/dev/null; then FETCH="curl"; fi
if [ -z "${FETCH}" ] && command -v wget &>/dev/null; then FETCH="wget"; fi
[ -n "${FETCH}" ] || { echo "未找到 curl/wget，无法下载"; exit 1; }

OK=0
for url in "${URL_OFFICIAL}" "${URL_ALIYUN}"; do
  echo "下载: ${url}"
  if [ "${FETCH}" = "curl" ]; then
    curl -fsSL --connect-timeout 10 "${url}" -o kubectl && OK=1
  else
    wget -q --timeout=10 "${url}" -O kubectl && OK=1
  fi
  [ "${OK}" = "1" ] && break
  echo "该源失败，尝试下一个"
done
[ "${OK}" = "1" ] || { echo "下载失败，请检查网络或版本号是否存在"; exit 1; }

chmod +x kubectl
# 校验二进制可执行，避免把错误页当二进制装上
./kubectl version --client -o json &>/dev/null || { echo "下载内容不是有效 kubectl，可能被网关拦截"; exit 1; }

mkdir -p "${INSTALL_DIR}"
install -m 0755 kubectl "${INSTALL_DIR}/kubectl"
rm -rf "${TMP}"

echo "kubectl 安装完成: ${INSTALL_DIR}/kubectl"
"${INSTALL_DIR}/kubectl" version --client
echo ""
echo "== 集群侧版本 =="
kubectl version -o json 2>/dev/null | sed -n 's/.*"gitVersion": *"\([^"]*\)".*/  gitVersion: \1/p' || true
