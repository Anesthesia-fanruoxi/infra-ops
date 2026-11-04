#!/bin/bash
set -e

command -v docker &>/dev/null || { echo "未检测到 Docker，请先执行「安装 Docker」模板"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板（含 compose-plugin）"; exit 1; }

# ==== 参数 ====
PORT="{{port}}"
HOME_DIR="{{home_dir}}"
JAVA_OPTS="{{java_opts}}"
IMAGE="{{image}}"
CONTAINER=elasticsearch

[ -n "${PORT}" ] || PORT=9200
[ -n "${HOME_DIR}" ] || HOME_DIR=/data/elasticsearch
[ -n "${JAVA_OPTS}" ] || JAVA_OPTS="-Xms512m -Xmx512m"
[ -n "${IMAGE}" ] || IMAGE="docker.elastic.co/elasticsearch/elasticsearch:8.11.0"

DATA_DIR="${HOME_DIR}/data"
SECRET_FILE="${HOME_DIR}/secrets.env"

if [ -d "/data/middleware/elasticsearch" ] && [ ! -d "${HOME_DIR}" ]; then
  echo "警告: 检测到旧版数据目录 /data/middleware/elasticsearch，如需保留历史数据请先迁移到 ${HOME_DIR}，或将服务主目录填为旧路径"
fi

# ==== elastic 密码：平台托管，不再让使用者填写 ====
# ES 的 ELASTIC_PASSWORD 只在数据目录为空（首次初始化）时生效：重跑时改环境变量并不会改已有密码，
# 所以「提供一个密码输入框」本身就是误导。这里改为：
#   - secrets.env 里已有密码 → 原样复用（它就是数据目录里生效的那把）
#   - 没有 → 自动生成并落盘
# 旧数据（没有 secrets.env）在启动失败后用官方 reset-password 对齐，见下方。
PASS_REUSED="false"
ES_PASS=""
if [ -f "${SECRET_FILE}" ]; then
  ES_PASS="$(sed -n 's/^ELASTIC_PASSWORD=//p' "${SECRET_FILE}" | tail -1)"
fi
if [ -n "${ES_PASS}" ]; then
  PASS_REUSED="true"
else
  ES_PASS="$(openssl rand -hex 16 2>/dev/null || head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-32)"
fi

# 旧数据判定要在建目录之前：data/nodes 有内容说明是之前初始化过的实例（密码已固化在数据里）
HAS_DATA="false"
if [ -d "${DATA_DIR}/nodes" ]; then HAS_DATA="true"; fi

# ==== 共享网络 ====
NET=middleware_net
docker network inspect "${NET}" &>/dev/null || docker network create "${NET}"

# ==== 数据目录（ES 容器内 uid=1000） ====
mkdir -p "${DATA_DIR}"
chown -R 1000:0 "${DATA_DIR}"
chmod -R 755 "${DATA_DIR}"
rm -f "${DATA_DIR}/node.lock"

# ==== 敏感凭据落盘（env_file 不做插值，密码含 $ 等特殊字符也安全） ====
umask 077
printf 'ELASTIC_PASSWORD=%s\n' "${ES_PASS}" > "${SECRET_FILE}"
umask 022

# ==== 迁移旧版 docker run 容器（数据目录保留） ====
if docker ps -a --format '{{.Names}}' | grep -qx "${CONTAINER}"; then
  PROJ="$(docker inspect --format='{{index .Config.Labels "com.docker.compose.project"}}' "${CONTAINER}" 2>/dev/null || true)"
  if [ -z "${PROJ}" ]; then
    echo "检测到旧版 docker run 容器，迁移为 compose 管理（数据保留）"
    docker rm -f "${CONTAINER}" &>/dev/null || true
  fi
fi

# ==== 生成 compose 文件 ====
cat > "${HOME_DIR}/compose.yml" <<'YAMLEOF'
name: elasticsearch
services:
  elasticsearch:
    image: {{image}}
    container_name: elasticsearch
    restart: always
    ports:
      - "{{port}}:9200"
    env_file:
      - secrets.env
    environment:
      - discovery.type=single-node
      - xpack.security.enabled=true
      - xpack.security.http.ssl.enabled=false
      - ES_JAVA_OPTS={{java_opts}}
    volumes:
      - {{home_dir}}/data:/usr/share/elasticsearch/data
    ulimits:
      memlock: -1
    healthcheck:
      test: ["CMD-SHELL", "curl -sf -u elastic:$${ELASTIC_PASSWORD} http://localhost:9200/_cluster/health || exit 1"]
      interval: 10s
      timeout: 10s
      retries: 30
    networks:
      - middleware_net

networks:
  middleware_net:
    external: true
YAMLEOF

# ==== 拉取并启动（compose 幂等：配置未变不动，变了自动 recreate） ====
echo "拉取镜像 ${IMAGE}"
docker compose -f "${HOME_DIR}/compose.yml" pull
docker compose -f "${HOME_DIR}/compose.yml" up -d

wait_healthy() { # wait_healthy <次数>
  local n="$1" st
  for _ in $(seq 1 "${n}"); do
    st="$(docker inspect -f '{{.State.Health.Status}}' "${CONTAINER}" 2>/dev/null || echo unknown)"
    if [ "${st}" = "healthy" ]; then return 0; fi
    sleep 3
  done
  return 1
}

# reset_es_password 用 ES 自带工具把 elastic 密码改成随机值并输出（-s 只打印密码、-b 不交互）。
# 模板关闭了 HTTPS，所以显式指定 http 端点；失败返回非 0，由调用方给出人工指引。
reset_es_password() {
  local out pass
  out="$(docker exec "${CONTAINER}" bin/elasticsearch-reset-password -u elastic -s -b --url http://127.0.0.1:9200 2>/dev/null | tr -d '\r')" || return 1
  pass="$(printf '%s\n' "${out}" | sed -n 's/^New password: //p' | tail -1)"
  if [ -z "${pass}" ]; then
    pass="$(printf '%s\n' "${out}" | grep -vE '^[[:space:]]*$|^[Ww]arning' | tail -1)"
  fi
  [ -n "${pass}" ] || return 1
  printf '%s' "${pass}"
}

READY=0
if wait_healthy 60; then READY=1; fi

# 已有数据但密码对不上（旧数据没有 secrets.env，或密码被手工改过）：自动对齐成本次这把，
# 避免「环境变量换了密码、实例却还是旧密码」这种静默不一致。
if [ "${READY}" != "1" ] && [ "${HAS_DATA}" = "true" ]; then
  echo "检测到已有数据但密码不匹配，尝试重置 elastic 密码 ..."
  NEW_PASS="$(reset_es_password || true)"
  if [ -n "${NEW_PASS}" ]; then
    ES_PASS="${NEW_PASS}"
    umask 077
    printf 'ELASTIC_PASSWORD=%s\n' "${ES_PASS}" > "${SECRET_FILE}"
    umask 022
    echo "密码已重置并写回 ${SECRET_FILE}，重启容器让健康检查使用新密码 ..."
    docker compose -f "${HOME_DIR}/compose.yml" up -d
    if wait_healthy 40; then READY=1; fi
  else
    echo "自动重置失败（容器可能尚未起来）。可在主机执行："
    echo "  docker exec ${CONTAINER} bin/elasticsearch-reset-password -u elastic --url http://127.0.0.1:9200"
    echo "  然后把新密码写入 ${SECRET_FILE} 并重跑本模板"
  fi
fi

if [ "${READY}" != "1" ]; then
  echo "Elasticsearch 启动超时或认证失败，最近日志:"
  docker logs "${CONTAINER}" --tail 40 2>&1 || true
  exit 1
fi

echo "Elasticsearch 已就绪: http://{{__ip}}:${PORT}（数据目录 ${DATA_DIR}）"
echo "elastic 账号: elastic / ${ES_PASS}"
if [ "${PASS_REUSED}" = "true" ]; then
  echo "密码沿用 ${SECRET_FILE} 中的值（重跑不会改动已有密码）"
else
  echo "密码为平台自动生成，已写入 ${SECRET_FILE}（重跑会复用同一密码）"
fi
echo "compose 文件: ${HOME_DIR}/compose.yml（改参数后 docker compose -f ${HOME_DIR}/compose.yml up -d 生效）"
