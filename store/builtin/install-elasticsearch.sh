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

# ==== elastic 密码：可自定义，留空自动生成 ====
# ES 的 ELASTIC_PASSWORD 只在数据目录为空（首次初始化）时生效：重跑时改环境变量并不会改已有密码。
# 所以「填了要能改、不填要能复用」必须分开处理：
#   - 填了自定义密码 → 目标就是它；已有数据且与数据里生效的旧密码不同时，启动后经 _security API 真正改密；
#   - 没填 → 沿用 secrets.env 里那把（即数据里生效的），连文件都没有才随机生成。
# 密码经 heredoc 读入（分隔符加引号 = 不做任何 shell 展开），含 $ ` " \ 也不会被解释，只要求单行。
ES_PASS_IN=""
IFS= read -r ES_PASS_IN <<'__ES_PASS_END__' || true
{{elastic_password}}
__ES_PASS_END__
ES_PASS_IN="${ES_PASS_IN%$'\r'}"

OLD_PASS=""
if [ -f "${SECRET_FILE}" ]; then
  OLD_PASS="$(sed -n 's/^ELASTIC_PASSWORD=//p' "${SECRET_FILE}" | tail -1)"
fi

gen_password() {
  openssl rand -hex 16 2>/dev/null || head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-32
}

ES_PASS=""
PASS_SOURCE="generated"
ALIGN_DONE="false"
if [ -n "${ES_PASS_IN}" ]; then
  ES_PASS="${ES_PASS_IN}"
  PASS_SOURCE="custom"
  if [ "${#ES_PASS}" -lt 6 ]; then
    echo "自定义密码过短：Elasticsearch 要求 elastic 密码至少 6 位"
    exit 1
  fi
  case "${ES_PASS}" in
    *[[:cntrl:]]*) echo "自定义密码不能包含制表符等控制字符"; exit 1;;
  esac
elif [ -n "${OLD_PASS}" ]; then
  ES_PASS="${OLD_PASS}"
  PASS_SOURCE="reused"
else
  ES_PASS="$(gen_password)"
fi

# 旧数据判定要在建目录之前：data/nodes 有内容说明是之前初始化过的实例（密码已固化在数据里）
HAS_DATA="false"
if [ -d "${DATA_DIR}/nodes" ]; then HAS_DATA="true"; fi

# ==== 跨大版本降级预检 ====
# ES 9.x 在数据目录写的是 nodes「标记文件」（声明最低兼容 8.0），7.x/8.x 读到它直接拒绝启动：
#   data path [...] is not compatible with Elasticsearch v7.17.6, perhaps it has already been upgraded
# 这一步提前拦住并给出处理办法，别让人去啃一屏 Java 栈；也避免在注定失败的目录上继续写 secrets.env。
if [ -f "${DATA_DIR}/nodes" ]; then
  MARK="$(head -n 1 "${DATA_DIR}/nodes" 2>/dev/null | tr -d '\r')"
  echo "数据目录 ${DATA_DIR} 已被更高版本的 Elasticsearch 初始化过："
  echo "  ${MARK:-${DATA_DIR}/nodes}"
  echo "Elasticsearch 不支持跨大版本降级（9.x 写入的数据不能给 8.x / 7.x 用），镜像 ${IMAGE} 启动必然失败。二选一："
  echo "  1) 保留数据：把镜像改回写这份数据的版本（9.x），例如 docker.elastic.co/elasticsearch/elasticsearch:9.5.3；"
  echo "  2) 不要旧数据：先停掉占用该目录的实例，再备份并清空 ——"
  echo "     mv ${DATA_DIR} ${DATA_DIR}.bak.$(date +%Y%m%d%H%M%S)"
  echo "     然后重跑本模板（secrets.env 里的密码会被沿用，新实例用同一把密码初始化）"
  exit 1
fi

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

# json_escape 转义 JSON 字符串里的反斜杠与双引号（自定义密码可能包含它们）。
json_escape() { printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'; }

# es_change_password <当前密码> <目标密码>：走 _security API 权威改密，返回 0 表示真的生效了。
# 不用 elasticsearch-reset-password 是因为它只能生成随机密码，做不到「改成使用者指定的那个」；
# 密码经环境无关的 stdin 送进容器，避免在 shell 引号里二次转义。
es_change_password() {
  local cur="$1" want="$2" code
  [ -n "${cur}" ] && [ -n "${want}" ] || return 1
  code="$(printf '{"password":"%s"}' "$(json_escape "${want}")" | \
    docker exec -i "${CONTAINER}" curl -s -o /dev/null -w '%{http_code}' \
      -u "elastic:${cur}" -XPOST \
      "http://127.0.0.1:9200/_security/user/elastic/_password" \
      -H 'Content-Type: application/json' --data-binary @- 2>/dev/null || true)"
  [ "${code}" = "200" ]
}

READY=0
if wait_healthy 60; then READY=1; fi

# 只有「目标密码 ≠ 数据里生效的密码」才值得改密，否则启动慢也会被误判成密码问题并白白重置。
NEED_ALIGN="false"
if [ -z "${OLD_PASS}" ] || [ "${OLD_PASS}" != "${ES_PASS}" ]; then NEED_ALIGN="true"; fi

if [ "${READY}" != "1" ] && [ "${HAS_DATA}" = "true" ] && [ "${NEED_ALIGN}" = "true" ]; then
  echo "检测到已有数据但密码与本次目标不一致，尝试对齐 elastic 密码 ..."
  # 1) secrets.env 里还有旧密码：直接用它改，不需要重置；
  # 2) 没有旧密码记录（旧版本数据 / 被手工改过）：先官方重置成随机值，再用随机值改回目标。
  if [ -n "${OLD_PASS}" ] && es_change_password "${OLD_PASS}" "${ES_PASS}"; then
    ALIGN_DONE="true"
  else
    TMP_PASS="$(reset_es_password || true)"
    if [ -n "${TMP_PASS}" ] && es_change_password "${TMP_PASS}" "${ES_PASS}"; then
      ALIGN_DONE="true"
    fi
  fi
  if [ "${ALIGN_DONE}" = "true" ]; then
    umask 077
    printf 'ELASTIC_PASSWORD=%s\n' "${ES_PASS}" > "${SECRET_FILE}"
    umask 022
    echo "密码已改为本次目标值并写回 ${SECRET_FILE}，等待健康检查 ..."
    if wait_healthy 40; then READY=1; fi
  else
    echo "自动改密失败（容器可能尚未起来，或该镜像不支持 _security API）。可在主机执行："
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
case "${PASS_SOURCE}" in
  custom)
    if [ "${ALIGN_DONE}" = "true" ]; then
      echo "密码为模板中自定义，已在已有实例上完成改密，并写入 ${SECRET_FILE}"
    else
      echo "密码为模板中自定义，已写入 ${SECRET_FILE}（重跑沿用同一密码）"
    fi
    ;;
  reused)
    echo "未填写自定义密码，沿用 ${SECRET_FILE} 中的值（重跑不会改动已有密码）"
    ;;
  *)
    echo "密码为平台自动生成，已写入 ${SECRET_FILE}（重跑会复用同一密码）"
    ;;
esac
echo "compose 文件: ${HOME_DIR}/compose.yml（改参数后 docker compose -f ${HOME_DIR}/compose.yml up -d 生效）"
