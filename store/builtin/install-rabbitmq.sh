#!/bin/bash
set -e

command -v docker &>/dev/null || { echo "未检测到 Docker，请先执行「安装 Docker」模板"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板（含 compose-plugin）"; exit 1; }

# ==== 参数 ====
AMQP_PORT="{{amqp_port}}"
MGMT_PORT="{{mgmt_port}}"
MQ_USER="{{username}}"
MQ_PASS="{{password}}"
IMAGE="{{image}}"
INSTALL_PLUGIN="{{delayed_plugin}}"
CONTAINER=rabbitmq
HOME_DIR="{{home_dir}}"

if [ -d "/data/middleware/rabbitmq" ] && [ ! -d "${HOME_DIR}" ]; then
  echo "警告: 检测到旧版数据目录 /data/middleware/rabbitmq，如需保留历史数据请先迁移到 ${HOME_DIR}，或将服务主目录填为旧路径"
fi
# 插件版本按镜像标签推导，与套件 store/stacks/rabbitmq/assets.go 的版本矩阵严格同源：
# 平台若已把对应 .ez 分发到 ${HOME_DIR}/plugins（优先走本地），下面的下载整段不会执行。
IMAGE_TAG="${IMAGE##*:}"
SERIES="$(printf '%s' "${IMAGE_TAG}" | grep -oE '^[0-9]+\.[0-9]+' || true)"
[ -n "${SERIES}" ] || SERIES="3.11"
case "${SERIES}" in
  4.2) PLUGIN_VER="4.2.0"; PLUGIN_TAG="v4.2.0" ;;
  4.1) PLUGIN_VER="4.1.0"; PLUGIN_TAG="v4.1.0" ;;
  4.0) PLUGIN_VER="4.0.7"; PLUGIN_TAG="v4.0.7" ;;
  3.13) PLUGIN_VER="3.13.0"; PLUGIN_TAG="v3.13.0" ;;
  3.12) PLUGIN_VER="3.12.0"; PLUGIN_TAG="v3.12.0" ;;
  3.11) PLUGIN_VER="3.11.1"; PLUGIN_TAG="3.11.1" ;;
  3.10) PLUGIN_VER="3.10.2"; PLUGIN_TAG="3.10.2" ;;
  *) PLUGIN_VER="${SERIES}.0"; PLUGIN_TAG="v${PLUGIN_VER}" ;;
esac
PLUGIN_NAME="rabbitmq_delayed_message_exchange-${PLUGIN_VER}.ez"

[ -n "${MQ_PASS}" ] || { echo "管理员密码不能为空"; exit 1; }
case "${INSTALL_PLUGIN}" in yes|no) ;; *) echo "delayed_plugin 仅支持 yes/no: ${INSTALL_PLUGIN}"; exit 1 ;; esac

# ==== 共享网络 ====
NET=middleware_net
docker network inspect "${NET}" &>/dev/null || docker network create "${NET}"

PLUGIN_VOL=""
if [ "${INSTALL_PLUGIN}" = "yes" ]; then
  WORK_DIR="${HOME_DIR}/plugins"
  mkdir -p "${WORK_DIR}"
  PLUGIN_FILE="${WORK_DIR}/${PLUGIN_NAME}"
  if [ -s "${PLUGIN_FILE}" ]; then
    # 平台部署前已把本地资产分发到这里（优先走本地），不需要再联网
    echo "延迟队列插件已就位（平台分发或历史文件），跳过下载: ${PLUGIN_FILE}"
  else
    # 本地没有才现场下载：GitHub 官方 release，失败轮换加速地址（共 6 次，顺序与平台代下一致）
    SRC_URL="https://github.com/rabbitmq/rabbitmq-delayed-message-exchange/releases/download/${PLUGIN_TAG}/${PLUGIN_NAME}"
    PROXIES=("https://gh-proxy.com" "https://gh.ddlc.top" "https://ghfast.top" "")
    OK=0
    for i in 1 2 3 4 5 6; do
      P="${PROXIES[$(( (i-1) % 4 ))]}"
      URL="${P}${SRC_URL}"
      echo "本地无插件文件，现场下载 (尝试 ${i}/6): ${URL}"
      if curl -sfL --connect-timeout 10 --max-time 300 "${URL}" -o "${PLUGIN_FILE}" && [ "$(stat -c%s "${PLUGIN_FILE}" 2>/dev/null || echo 0)" -gt 10000 ]; then
        OK=1; break
      fi
      rm -f "${PLUGIN_FILE}"
      sleep 2
    done
    [ "${OK}" = "1" ] || { echo "插件下载失败。建议在平台「部署资产」处上传 ${PLUGIN_NAME} 后重跑（平台会直接分发到 ${WORK_DIR}），或手动放置到 ${PLUGIN_FILE}"; exit 1; }
  fi
  echo "插件文件: ${PLUGIN_FILE} ($(( $(stat -c%s "${PLUGIN_FILE}") / 1024 )) KB)"
  PLUGIN_VOL="      - ${PLUGIN_FILE}:/opt/rabbitmq/plugins/${PLUGIN_NAME}"
fi

# ==== 敏感凭据落盘（env_file 不做插值，密码含 $ 等特殊字符也安全） ====
mkdir -p "${HOME_DIR}"
umask 077
printf 'RABBITMQ_DEFAULT_USER=%s\nRABBITMQ_DEFAULT_PASS=%s\n' "${MQ_USER}" "${MQ_PASS}" > "${HOME_DIR}"/secrets.env
umask 022

# ==== 迁移旧版 docker run 容器 ====
if docker ps -a --format '{{.Names}}' | grep -qx "${CONTAINER}"; then
  PROJ="$(docker inspect --format='{{index .Config.Labels "com.docker.compose.project"}}' "${CONTAINER}" 2>/dev/null || true)"
  if [ -z "${PROJ}" ]; then
    echo "检测到旧版 docker run 容器，迁移为 compose 管理"
    docker rm -f "${CONTAINER}" &>/dev/null || true
  fi
fi

# ==== 生成 compose 文件（插件卷按需注入） ====
cat > "${HOME_DIR}/compose.yml" <<'YAMLEOF'
name: rabbitmq
services:
  rabbitmq:
    image: {{image}}
    container_name: rabbitmq
    restart: always
    ports:
      - "{{amqp_port}}:5672"
      - "{{mgmt_port}}:15672"
    env_file:
      - secrets.env
    volumes:
__PLUGIN_VOL__
    hostname: rabbitmq
    networks:
      - middleware_net

networks:
  middleware_net:
    external: true
YAMLEOF
if [ -n "${PLUGIN_VOL}" ]; then
  sed -i "s|__PLUGIN_VOL__|${PLUGIN_VOL}|" "${HOME_DIR}/compose.yml"
else
  # 无插件卷时一并删除空的 volumes: 键，避免 compose 校验报错
  sed -i '/__PLUGIN_VOL__/d; /^    volumes:$/d' "${HOME_DIR}/compose.yml"
fi

# ==== 拉取并启动（compose 幂等：配置未变不动，变了自动 recreate） ====
echo "拉取镜像 ${IMAGE}"
docker compose -f "${HOME_DIR}/compose.yml" pull
docker compose -f "${HOME_DIR}/compose.yml" up -d

# ==== 等待就绪 ====
READY=0
for _ in $(seq 1 45); do
  if docker exec "${CONTAINER}" rabbitmqctl status &>/dev/null; then READY=1; break; fi
  sleep 2
done
if [ "${READY}" != "1" ]; then
  echo "RabbitMQ 启动超时，最近日志:"
  docker logs "${CONTAINER}" --tail 30 2>&1 || true
  exit 1
fi

# ==== 启用延迟队列插件 ====
if [ "${INSTALL_PLUGIN}" = "yes" ]; then
  if docker exec "${CONTAINER}" rabbitmq-plugins list 2>/dev/null | grep -q "rabbitmq_delayed_message_exchange.*E\*"; then
    echo "延迟队列插件已启用，跳过"
  else
    if docker exec "${CONTAINER}" rabbitmq-plugins enable rabbitmq_delayed_message_exchange; then
      echo "延迟队列插件启用成功（交换机类型 x-delayed-message，发送时设置 x-delay 头部，单位毫秒）"
    else
      echo "插件启用失败，可手动执行: docker exec ${CONTAINER} rabbitmq-plugins enable rabbitmq_delayed_message_exchange"
      exit 1
    fi
  fi
fi

echo "RabbitMQ 已就绪: AMQP {{__ip}}:${AMQP_PORT}，管理界面 http://{{__ip}}:${MGMT_PORT}（${MQ_USER}）"
echo "compose 文件: ${HOME_DIR}/compose.yml（改参数后 docker compose -f ${HOME_DIR}/compose.yml up -d 生效）"
