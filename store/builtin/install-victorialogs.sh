#!/bin/bash
set -e

command -v docker &>/dev/null || { echo "未检测到 Docker，请先执行「安装 Docker」模板"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板（含 compose-plugin）"; exit 1; }

# ==== 参数 ====
PORT="{{port}}"
HOME_DIR="{{home_dir}}"
RETENTION_DAYS="{{retention_days}}"
IMAGE="{{image}}"
ENABLE_AUTH="{{enable_auth}}"
AUTH_USER="{{auth_username}}"
AUTH_PASS="{{auth_password}}"
VMAUTH_IMAGE="{{vmauth_image}}"

RETENTION_DAYS=${RETENTION_DAYS:-30}
AUTH_USER=${AUTH_USER:-admin}
VMAUTH_IMAGE=${VMAUTH_IMAGE:-victoriametrics/vmauth:v1.150.0}

# 两个镜像填反是这套模板最容易踩的坑：victorialogs 容器拿到 vmauth 镜像后会被塞
# -storageDataPath、vmauth 容器拿到 victoria-logs 镜像后会被塞 -auth.config，
# 两边都只报 "flag provided but not defined" 然后 exit 1 无限重启——日志里完全看不出
# 是镜像的问题。名字是互斥的，直接换回来并明说。
if [[ "${IMAGE}" == *vmauth* && "${VMAUTH_IMAGE}" == *victoria-logs* ]]; then
  echo "检测到两个镜像填反（VictoriaLogs=${IMAGE} / vmauth=${VMAUTH_IMAGE}），已自动交换"
  _img_swap="${IMAGE}"
  IMAGE="${VMAUTH_IMAGE}"
  VMAUTH_IMAGE="${_img_swap}"
  unset _img_swap
fi
if [[ "${IMAGE}" != *victoria-logs* && "${IMAGE}" != *victoria-logs-prod* ]]; then
  echo "提示：VictoriaLogs 镜像为 ${IMAGE}，不是 victoria-logs 官方命名；若启动报 flag 未定义，先确认镜像没拿错"
fi

case "${ENABLE_AUTH}" in
  yes|YES|true|TRUE|1|on|ON) ENABLE_AUTH=yes ;;
  *) ENABLE_AUTH=no ;;
esac

# 开启鉴权且密码留空：随机生成一把，并在部署日志里明文打出（方便首次登录）
AUTH_PASS_GENERATED=0
if [ "${ENABLE_AUTH}" = "yes" ] && [ -z "${AUTH_PASS}" ]; then
  AUTH_PASS="$(openssl rand -hex 12 2>/dev/null || head -c 24 /dev/urandom | md5sum | cut -c1-20)"
  AUTH_PASS_GENERATED=1
  echo "鉴权密码未填写，已随机生成（见文末）"
fi

# YAML 双引号转义（用户名/密码可能含 : " \ 等）
yaml_quote() {
  local s=$1
  s=${s//\\/\\\\}
  s=${s//\"/\\\"}
  printf '"%s"' "${s}"
}

# ==== 共享网络（供其他中间件容器按名字互访） ====
NET=middleware_net
docker network inspect "${NET}" &>/dev/null || docker network create "${NET}"

mkdir -p "${HOME_DIR}/data"
if [ "${ENABLE_AUTH}" = "yes" ]; then
  mkdir -p "${HOME_DIR}/conf"
fi

# ==== 可选：vmauth Basic Auth 配置 ====
# 开启鉴权时：VictoriaLogs 不对外暴露端口，仅 middleware_net 内可达；
# 对外由 vmauth 监听 PORT，校验账号后反代到 http://victorialogs:9428/
if [ "${ENABLE_AUTH}" = "yes" ]; then
  cat > "${HOME_DIR}/conf/vmauth.yml" <<YAMLEOF
# 由「部署 VictoriaLogs（vmlog）」模板生成；改账号后需 docker compose up -d
users:
  - username: $(yaml_quote "${AUTH_USER}")
    password: $(yaml_quote "${AUTH_PASS}")
    url_prefix: "http://victorialogs:9428/"
YAMLEOF
  chmod 600 "${HOME_DIR}/conf/vmauth.yml"
  echo "已开启鉴权：对外经 vmauth Basic Auth（用户 ${AUTH_USER}）"
fi

# ==== 生成 compose 文件 ====
if [ "${ENABLE_AUTH}" = "yes" ]; then
  cat > "${HOME_DIR}/compose.yml" <<YAMLEOF
services:
  victorialogs:
    image: ${IMAGE}
    container_name: victorialogs
    restart: always
    # 不映射宿主机端口：只允许经 vmauth / 同网容器访问
    expose:
      - "9428"
    volumes:
      - ${HOME_DIR}/data:/vlogs
    command:
      - -storageDataPath=/vlogs
      - -retentionPeriod=${RETENTION_DAYS}d
      - -httpListenAddr=:9428
    healthcheck:
      test: ["CMD", "/victoria-logs-prod", "-healthcheck", "-httpListenAddr=:9428"]
      interval: 15s
      timeout: 5s
      retries: 5
      start_period: 10s
    networks:
      - middleware_net

  vmauth:
    image: ${VMAUTH_IMAGE}
    container_name: victorialogs-vmauth
    restart: always
    depends_on:
      - victorialogs
    ports:
      - "${PORT}:8427"
    volumes:
      - ${HOME_DIR}/conf/vmauth.yml:/etc/vmauth/auth.yml:ro
    command:
      - -auth.config=/etc/vmauth/auth.yml
      - -httpListenAddr=:8427
    networks:
      - middleware_net

networks:
  middleware_net:
    external: true
YAMLEOF
  SVC=victorialogs-vmauth
else
  # 无鉴权：VictoriaLogs 直接对外；若上次开过鉴权，顺带停掉旧 vmauth 容器名冲突
  docker rm -f victorialogs-vmauth &>/dev/null || true
  cat > "${HOME_DIR}/compose.yml" <<YAMLEOF
services:
  victorialogs:
    image: ${IMAGE}
    container_name: victorialogs
    restart: always
    ports:
      - "${PORT}:9428"
    volumes:
      - ${HOME_DIR}/data:/vlogs
    command:
      - -storageDataPath=/vlogs
      - -retentionPeriod=${RETENTION_DAYS}d
      - -httpListenAddr=:9428
    healthcheck:
      test: ["CMD", "/victoria-logs-prod", "-healthcheck", "-httpListenAddr=:9428"]
      interval: 15s
      timeout: 5s
      retries: 5
      start_period: 10s
    networks:
      - middleware_net

networks:
  middleware_net:
    external: true
YAMLEOF
  SVC=victorialogs
fi

# ==== 拉取并启动 ====
echo "拉取镜像"
docker compose -f "${HOME_DIR}/compose.yml" pull
docker compose -f "${HOME_DIR}/compose.yml" up -d --remove-orphans

# ==== 健康检查 ====
READY=0
for _ in $(seq 1 25); do
  if [ "${ENABLE_AUTH}" = "yes" ]; then
    # vmauth 本身无 /health；用带鉴权的请求探 VictoriaLogs（经代理）
    if curl -sf -u "${AUTH_USER}:${AUTH_PASS}" "http://127.0.0.1:${PORT}/health" >/dev/null 2>&1 \
      || wget -q -O /dev/null --user="${AUTH_USER}" --password="${AUTH_PASS}" "http://127.0.0.1:${PORT}/health" 2>/dev/null; then
      READY=1; break
    fi
  else
    if [ "$(docker inspect --format='{{.State.Health.Status}}' victorialogs 2>/dev/null)" = "healthy" ]; then
      READY=1; break
    fi
    if curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null 2>&1 \
      || wget -q -O /dev/null "http://127.0.0.1:${PORT}/health" 2>/dev/null; then
      READY=1; break
    fi
  fi
  sleep 2
done
if [ "${READY}" != "1" ]; then
  echo "VictoriaLogs 健康检查失败，最近日志:"
  docker compose -f "${HOME_DIR}/compose.yml" logs --tail 40 2>&1 || true
  exit 1
fi

echo "VictoriaLogs（vmlog）已就绪: http://{{__ip}}:${PORT}"
if [ "${ENABLE_AUTH}" = "yes" ]; then
  echo "  鉴权方式      : vmauth Basic Auth（用户 ${AUTH_USER}）"
  if [ "${AUTH_PASS_GENERATED}" = "1" ]; then
    echo "  鉴权密码      : ${AUTH_PASS}  ← 随机生成，请立即保存"
  else
    echo "  鉴权密码      : （使用你填写的密码）"
  fi
  echo "  日志查询界面 : http://{{__ip}}:${PORT}/select/vmui  （浏览器会弹登录框）"
  echo "  写入入口      : http://{{__ip}}:${PORT}/insert/jsonline"
  echo "  curl 示例     : curl -u '${AUTH_USER}:${AUTH_PASS}' http://{{__ip}}:${PORT}/health"
  echo "  vmauth 配置   : ${HOME_DIR}/conf/vmauth.yml"
else
  echo "  鉴权方式      : 未开启（直连 VictoriaLogs；生产建议打开鉴权开关）"
  echo "  日志查询界面 : http://{{__ip}}:${PORT}/select/vmui"
  echo "  写入入口      : http://{{__ip}}:${PORT}/insert/jsonline"
fi
echo "  数据目录      : ${HOME_DIR}/data（保留 ${RETENTION_DAYS} 天）"
echo "  compose 文件  : ${HOME_DIR}/compose.yml（改参数后 cd ${HOME_DIR} && docker compose up -d 生效）"
echo "  常用命令: cd ${HOME_DIR} && docker compose logs -f | docker compose restart | docker compose down"
