#!/bin/bash
set -e

command -v docker &>/dev/null || { echo "未检测到 Docker，请先执行「安装 Docker」模板"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板（含 compose-plugin）"; exit 1; }

# ==== 参数 ====
HTTP_PORT="{{http_port}}"
HTTPS_PORT="{{https_port}}"
CONSOLE_PORT="{{console_port}}"
HOME_DIR="{{home_dir}}"
IMAGE="{{image}}"
CONTAINER=higress-ai

[ -n "${HTTP_PORT}" ] || HTTP_PORT=8080
[ -n "${HTTPS_PORT}" ] || HTTPS_PORT=8443
[ -n "${CONSOLE_PORT}" ] || CONSOLE_PORT=8001
[ -n "${HOME_DIR}" ] || { echo "服务主目录不能为空"; exit 1; }
[ -n "${IMAGE}" ] || IMAGE="higress-registry.cn-hangzhou.cr.aliyuncs.com/higress/all-in-one:latest"

# 三个端口映射到同一宿主机时会直接冲突，部署前拦住，避免 compose 起一半才报错
if [ "${HTTP_PORT}" = "${HTTPS_PORT}" ] || [ "${HTTP_PORT}" = "${CONSOLE_PORT}" ] || [ "${HTTPS_PORT}" = "${CONSOLE_PORT}" ]; then
  echo "HTTP 端口 / HTTPS 端口 / 控制台端口 不能重复填写"
  exit 1
fi

# ==== 共享网络 ====
NET=middleware_net
docker network inspect "${NET}" &>/dev/null || docker network create "${NET}"

mkdir -p "${HOME_DIR}/data"

# ==== 生成 compose 文件（配置持久化在 ${HOME_DIR}/data） ====
cat > "${HOME_DIR}/compose.yml" <<YAMLEOF
name: higress
services:
  higress:
    image: ${IMAGE}
    container_name: ${CONTAINER}
    restart: unless-stopped
    ports:
      - "${HTTP_PORT}:8080"
      - "${HTTPS_PORT}:8443"
      - "${CONSOLE_PORT}:8001"
    volumes:
      - ${HOME_DIR}/data:/data
    environment:
      - MODE=full
    networks:
      - middleware_net

networks:
  middleware_net:
    external: true
YAMLEOF

# ==== 拉取并启动 ====
echo "拉取镜像 ${IMAGE}"
echo "All-in-One 镜像已内置网关与控制面全部组件，体积较大，首次拉取耗时较长"
docker compose -f "${HOME_DIR}/compose.yml" pull
docker compose -f "${HOME_DIR}/compose.yml" up -d

# ==== 等待控制台就绪（首启要拉起 apiserver/controller/pilot/gateway/console，给足 3 分钟） ====
READY=0
for _ in $(seq 1 90); do
  if (echo > "/dev/tcp/127.0.0.1/${CONSOLE_PORT}") >/dev/null 2>&1; then READY=1; break; fi
  sleep 2
done
if [ "${READY}" != "1" ]; then
  echo "Higress 启动超时，最近日志:"
  docker logs "${CONTAINER}" --tail 50 2>&1 || true
  exit 1
fi

echo "Higress 已就绪"
echo "  控制台:      http://{{__ip}}:${CONSOLE_PORT}/  （首次访问需初始化管理员账号）"
echo "  网关 HTTP:   http://{{__ip}}:${HTTP_PORT}"
echo "  网关 HTTPS:  https://{{__ip}}:${HTTPS_PORT}"
echo "数据目录: ${HOME_DIR}/data（配置持久化于此，请定期备份）"
echo "compose 文件: ${HOME_DIR}/compose.yml（改参数后 docker compose -f ${HOME_DIR}/compose.yml up -d 生效）"
echo "说明: 官方将 All-in-One/Standalone 模式定位为本地测试，生产环境建议使用 K8s + Helm 部署"
