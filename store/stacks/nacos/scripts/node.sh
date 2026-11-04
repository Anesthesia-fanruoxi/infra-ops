#!/bin/bash
set -e

# Nacos 集群节点部署脚本（host 网络，指定首节点）：
#   - 数据库必须是**已有的 MySQL**：脚本不创建 MySQL 实例，只读取连接地址；
#     库（nacos）、应用账号、权限、表结构全部由脚本自动完成（幂等），
#     所以使用者不需要预先建库、建用户、跑 SQL。
#   - 每个节点以 MODE=cluster + NACOS_SERVERS（全节点 ip:port）组集群，统一 NACOS_AUTH_TOKEN
#   - 表结构只由引导节点初始化，其余节点直接启动（未就绪时容器会自动重启重试）
#   - host 网络，HTTP 8848 / gRPC 9848/9849 直通宿主机，客户端直接连任一节点 ip:8848
#   - 全部服务收敛进单一 compose 文件 ${HOME_DIR}/compose.yml（只含 nacos 一个服务）。
#     历史版本曾在首节点自建 mysql 容器（nacos-mysql）；本版本不再创建，
#     检测到旧容器只提示、不删除，避免误伤仍在使用的数据目录。
# 模板参数: {{image}} {{cluster_name}} {{port}} {{nacos_token}} {{db_host}} {{db_admin_user}}
#          {{db_admin_password}} {{db_username}} {{db_password}} {{console_password}} {{home_dir}} {{image_registry}}
# 内置变量: {{__ip}} {{__seq}} {{__role}} {{__is_bootstrap}} {{__node_ips}} {{__master_ip}}

command -v docker &>/dev/null || { echo "未检测到 Docker"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板"; exit 1; }

# ==== 模板插值参数 ====
IMAGE="{{image}}"
CLUSTER_NAME="{{cluster_name}}"
PORT="{{port}}"
NACOS_TOKEN="{{nacos_token}}"
DB_HOST="{{db_host}}"
DB_ADMIN_USER="{{db_admin_user}}"
DB_ADMIN_PASS="{{db_admin_password}}"
DB_USER="{{db_username}}"
DB_PASS="{{db_password}}"
CONSOLE_PASS="{{console_password}}"
CONSOLE_HASH="{{console_password_hash}}"
HOME_DIR="{{home_dir}}"
IMAGE_REGISTRY="{{image_registry}}"
SELF_IP="{{__ip}}"
SELF_ID="{{__seq}}"
ROLE="{{__role}}"
IS_BOOTSTRAP="{{__is_bootstrap}}"
NODE_IPS="{{__node_ips}}"
MASTER_IP="{{__master_ip}}"
CONTAINER="nacos-${SELF_ID}"
LEGACY_MYSQL_CONTAINER="nacos-mysql"
COMPOSE="${HOME_DIR}/compose.yml"
PROJECT="nacos-${CLUSTER_NAME}"
GRPC_PORT=$((PORT + 1000))

[ -n "${IMAGE}" ] || IMAGE="nacos/nacos-server:v2.3.2"
[ -n "${CLUSTER_NAME}" ] || CLUSTER_NAME="nacos-cluster"
[ -n "${PORT}" ] || PORT=8848
[ -n "${NACOS_TOKEN}" ] || { echo "NACOS_AUTH_TOKEN 不能为空（≥32 字符，全节点必须一致）"; exit 1; }
[ -n "${DB_USER}" ] && [ -n "${DB_PASS}" ] || { echo "数据库用户名/密码不能为空（应由平台自动生成）"; exit 1; }
[ -n "${HOME_DIR}" ] || { echo "服务主目录不能为空"; exit 1; }
[ -n "${NODE_IPS}" ] || NODE_IPS="${SELF_IP}"
[ -n "${MASTER_IP}" ] || MASTER_IP="${SELF_IP}"

# ==== 数据库：必须是已有 MySQL ====
# 不再有「留空即首节点自建」的分支：集群部署不允许平台顺手拉起 MySQL 容器。
# 表单可写 host[:port]（由平台拆分后下发），脚本只认拆分好的 db_host / db_port。
[ -n "${DB_HOST}" ] || {
  echo "必须指定 MySQL 地址（host[:port]）：集群部署不会自动创建 MySQL 实例"; exit 1; }
# 地址与端口由平台一处拆分（api/shared.ApplyMySQLConn）：{{db_host}} 是裸主机，{{db_port}} 是端口。
# 脚本不再解析 host[:port] —— 每个脚本各拆一遍，拆漏一步就会拼出 ip:3306:3306。
DB_PORT="{{db_port}}"
MYSQL_HOST="${DB_HOST}"
[ -n "${MYSQL_HOST}" ] || { echo "MySQL 地址不合法（db_host 为空）：请选择 MySQL 连接或填写地址"; exit 1; }
[ -n "${DB_ADMIN_USER}" ] && [ -n "${DB_ADMIN_PASS}" ] || {
  echo "必须提供 MySQL 管理员账号与密码（db_admin_user / db_admin_password）：建库与建应用账号需要它"; exit 1; }
echo "使用已有 MySQL: ${MYSQL_HOST}:${DB_PORT}（库/账号/表结构由脚本自动创建并初始化）"

# 首节点：is_bootstrap 或 role=master 或 seq==1（表结构只由它初始化）
if [ "${IS_BOOTSTRAP}" != "true" ] && [ "${ROLE}" = "master" ]; then IS_BOOTSTRAP="true"; fi
if [ "${IS_BOOTSTRAP}" != "true" ] && [ "${SELF_ID}" = "1" ]; then IS_BOOTSTRAP="true"; fi

# 执行 SQL 用的客户端镜像：宿主机没装 mysql 客户端时临时起一个。
# 选了私有仓库就走仓库前缀，避免内网机器拉不到官方镜像。
MYSQL_CLIENT_IMAGE="mysql:8.0"
if [ -n "${IMAGE_REGISTRY}" ]; then
  MYSQL_CLIENT_IMAGE="${IMAGE_REGISTRY%/}/mysql:8.0"
fi

# 生成 NACOS_SERVERS：全节点 ip:port（空格分隔）
NACOS_SERVERS=""
IFS=',' read -ra IPS <<< "${NODE_IPS}"
for ip in "${IPS[@]}"; do
  ip_trim=$(echo "${ip}" | xargs)
  [ -n "${ip_trim}" ] || continue
  if [ -n "${NACOS_SERVERS}" ]; then NACOS_SERVERS="${NACOS_SERVERS} "; fi
  NACOS_SERVERS="${NACOS_SERVERS}${ip_trim}:${PORT}"
done
[ -n "${NACOS_SERVERS}" ] || { echo "生成 NACOS_SERVERS 失败"; exit 1; }

echo "=== Nacos 集群节点: ${SELF_IP} (master=${IS_BOOTSTRAP}) NACOS_SERVERS=${NACOS_SERVERS} ==="
mkdir -p "${HOME_DIR}"

migrate_old() {
  local C="$1"
  if docker ps -a --format '{{.Names}}' | grep -qx "${C}"; then
    local PROJ="$(docker inspect --format='{{index .Config.Labels "com.docker.compose.project"}}' "${C}" 2>/dev/null || true)"
    if [ -z "${PROJ}" ]; then
      echo "检测到旧容器（非 compose 管理）: ${C}，移除后重建"
      docker rm -f "${C}" &>/dev/null || true
    fi
  fi
}
# 容器已被别的 compose 项目接管时移除，避免 container_name 冲突
adopt_own_project() {
  local C="$1"
  docker ps -a --format '{{.Names}}' | grep -qx "${C}" || return 0
  local PROJ="$(docker inspect --format='{{index .Config.Labels "com.docker.compose.project"}}' "${C}" 2>/dev/null || true)"
  if [ -n "${PROJ}" ] && [ "${PROJ}" != "${PROJECT}" ]; then
    echo "容器 ${C} 属于旧 compose 项目 ${PROJ}，移除后并入 ${PROJECT}"
    docker rm -f "${C}" &>/dev/null || true
  fi
}

# ==== 旧版自建 MySQL：只提示，不动它 ====
# 历史版本的 compose 里带 mysql 服务（容器 nacos-mysql）。本版本不再管理它：
# 直接删容器可能误伤仍在使用的数据，所以交给使用者判断。
if docker ps -a --format '{{.Names}}' | grep -qx "${LEGACY_MYSQL_CONTAINER}"; then
  echo "提示: 检测到旧版自建 MySQL 容器 ${LEGACY_MYSQL_CONTAINER}。本版本不再创建/管理它："
  echo "      · 若仍要使用它，请把 MySQL 地址填为本机 IP:3306；"
  echo "      · 若已迁移到外部库，确认无用后可手工执行 docker rm -f ${LEGACY_MYSQL_CONTAINER}（数据目录 ${HOME_DIR}/mysql-data 不受影响）。"
fi
# 旧版把 MySQL 单独放在 mysql-compose.yml：文件本身已无意义，停掉后删除（不删数据目录）
for legacy in "${HOME_DIR}/mysql-compose.yml"; do
  [ -f "${legacy}" ] || continue
  echo "检测到旧版 compose: ${legacy}，停止后删除（仅删编排文件，不动数据目录）"
  docker compose -f "${legacy}" down --remove-orphans &>/dev/null || true
  rm -f "${legacy}"
done
migrate_old "${CONTAINER}"
adopt_own_project "${CONTAINER}"

# ================= 生成 compose 文件（只有 nacos 一个服务） =================
{
  echo "name: ${PROJECT}"
  echo "services:"
  cat <<YAMLEOF
  nacos:
    image: ${IMAGE}
    container_name: ${CONTAINER}
    restart: always
    network_mode: host
    environment:
      - MODE=cluster
      - PREFER_HOST_MODE=ip
      - NACOS_SERVERS=${NACOS_SERVERS}
      - NACOS_AUTH_ENABLE=true
      - NACOS_AUTH_TOKEN=${NACOS_TOKEN}
      - NACOS_AUTH_IDENTITY_KEY=serverIdentity
      - NACOS_AUTH_IDENTITY_VALUE=security
      - SPRING_DATASOURCE_PLATFORM=mysql
      - MYSQL_SERVICE_HOST=${MYSQL_HOST}
      - MYSQL_SERVICE_PORT=${DB_PORT}
      - MYSQL_SERVICE_USER=${DB_USER}
      - MYSQL_SERVICE_PASSWORD=${DB_PASS}
      - MYSQL_SERVICE_DB_NAME=nacos
      - JVM_XMS=512m
      - JVM_XMX=512m
      - JVM_XMN=256m
    volumes:
      - ${HOME_DIR}/data:/home/nacos/data
YAMLEOF
} > "${COMPOSE}"

echo "拉取镜像 ${IMAGE}"
docker compose -f "${COMPOSE}" pull

# ================= 数据库：建库 / 建用户（最小权限）/ 初始化表 =================
#
# 用户只需要给出一个已有 MySQL（地址 + 管理员账号密码），库、账号、权限、表结构
# 全部由脚本完成：不要求人工先去库里建用户、跑 SQL。
# 业务账号权限收在 nacos 库内（SELECT/INSERT/UPDATE/DELETE + DDL + INDEX/REFERENCES），
# 不给 GRANT OPTION / CREATE USER / FILE / PROCESS —— 这些是运维动作，不该属于应用账号。
DB_NAME="nacos"
ADMIN_USER="${DB_ADMIN_USER}"
ADMIN_PASS="${DB_ADMIN_PASS}"

# 统一执行 SQL：宿主机有 mysql 客户端就直接用，没有才借临时容器
mysql_as() { # mysql_as <user> <pass> [mysql 参数...]
  local U="$1" P="$2"
  shift 2
  if command -v mysql >/dev/null 2>&1; then
    MYSQL_PWD="${P}" mysql -h"${MYSQL_HOST}" -P"${DB_PORT}" -u"${U}" "$@"
  else
    docker run --rm -i --network host -e MYSQL_PWD="${P}" "${MYSQL_CLIENT_IMAGE}" \
      mysql -h"${MYSQL_HOST}" -P"${DB_PORT}" -u"${U}" "$@"
  fi
}
# 客户端镜像缺失时先拉取：docker run 会在无输出下自己拉，几十秒没日志容易被当成卡死
if ! command -v mysql >/dev/null 2>&1 && ! docker image inspect "${MYSQL_CLIENT_IMAGE}" >/dev/null 2>&1; then
  echo "[MySQL] 宿主机无 mysql 客户端，正在拉取客户端镜像 ${MYSQL_CLIENT_IMAGE}（首次较慢）..."
  docker pull "${MYSQL_CLIENT_IMAGE}" >/dev/null || {
    echo "拉取 ${MYSQL_CLIENT_IMAGE} 失败：请给目标机安装 mysql 客户端，或提前拉好该镜像"; exit 1; }
  echo "[MySQL] 客户端镜像就绪"
fi

mysql_exec() { mysql_as "${ADMIN_USER}" "${ADMIN_PASS}" "$@"; }

wait_db() { # wait_db <次数>
  for _ in $(seq 1 "$1"); do
    (echo > "/dev/tcp/${MYSQL_HOST}/${DB_PORT}") >/dev/null 2>&1 && return 0
    sleep 3
  done
  return 1
}

echo "校验 MySQL ${MYSQL_HOST}:${DB_PORT} ..."
wait_db 10 || { echo "无法连接 MySQL ${MYSQL_HOST}:${DB_PORT}，请确认地址、网络与防火墙"; exit 1; }

# 建库 + 建用户 + 授权：每个节点都跑（全部幂等）。
# 这样即使非首节点先执行，也不会因为「库/账号还不存在」而卡住；
# ALTER USER 保证重装时密码与本次参数一致（否则旧密码会一直生效）。
INIT_SQL="CREATE DATABASE IF NOT EXISTS ${DB_NAME} DEFAULT CHARACTER SET utf8mb4 DEFAULT COLLATE utf8mb4_unicode_ci;
CREATE USER IF NOT EXISTS '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}';
ALTER USER '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}';
GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, ALTER, INDEX, REFERENCES ON ${DB_NAME}.* TO '${DB_USER}'@'%';
FLUSH PRIVILEGES;"
if ! printf '%s\n' "${INIT_SQL}" | mysql_exec 2>/tmp/nacos_db_init.err; then
  echo "建库/建用户失败（管理员 ${ADMIN_USER}@${MYSQL_HOST}:${DB_PORT}）："
  tail -5 /tmp/nacos_db_init.err 2>/dev/null || true
  exit 1
fi
echo "[MySQL] 库 ${DB_NAME} 与账号 ${DB_USER} 已就绪（权限限定在 ${DB_NAME}.*）"

# 表结构只由首节点初始化：多节点同时 DROP/CREATE 表会互相踩踏。
if [ "${IS_BOOTSTRAP}" = "true" ]; then
  TABLE_COUNT=$(mysql_as "${DB_USER}" "${DB_PASS}" -N -s \
    -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='${DB_NAME}'" 2>/dev/null | tr -d '\r' | tail -1)
  [ -n "${TABLE_COUNT}" ] || TABLE_COUNT=0
  if [ "${TABLE_COUNT}" -gt 5 ]; then
    echo "[MySQL] nacos 表结构已存在（${TABLE_COUNT} 张），跳过初始化"
  else
    echo "[MySQL] 初始化 nacos 表结构..."
    umask 077
    cat > /tmp/nacos_init_cluster.sql <<'NACOSQLEOF'
@@NACOS_SQL@@
NACOSQLEOF
    umask 022
    # 用**业务账号**导入：既完成初始化，也顺带验证这把账号的 DDL 权限够不够
    if mysql_as "${DB_USER}" "${DB_PASS}" -D "${DB_NAME}" < /tmp/nacos_init_cluster.sql 2>/tmp/nacos_sql.err; then
      rm -f /tmp/nacos_init_cluster.sql
      echo "[MySQL] nacos 表结构初始化完成"
    else
      echo "初始化失败（账号 ${DB_USER} 权限不足或 SQL 有误），错误："
      tail -10 /tmp/nacos_sql.err 2>/dev/null || true
      exit 1
    fi
  fi
else
  echo "[MySQL] 非首节点：表结构由首节点初始化，本节点直接启动（未就绪时容器会自动重启重试）"
fi

# 控制台密码与参数对齐（仅首节点）：表可能由旧版本模板创建（默认 nacos/nacos），
# 也可能重装时参数变了。不做这一步，脚本打印的新密码根本登不进去。
if [ "${IS_BOOTSTRAP}" = "true" ]; then
  mysql_as "${DB_USER}" "${DB_PASS}" -D "${DB_NAME}" \
    -e "UPDATE users SET password='${CONSOLE_HASH}' WHERE username='nacos';" 2>/dev/null \
    && echo "[MySQL] 控制台账号 nacos 密码已同步为本次参数" \
    || echo "[MySQL] 警告：控制台密码同步失败（users 表可能不存在），首次登录请用默认密码并立即修改"
fi

# ================= 部署 Nacos 节点 =================
docker compose -f "${COMPOSE}" up -d nacos

# ================= 就绪检查（控制台 + 集群成员） =================
READY=0
for _ in $(seq 1 60); do
  if docker logs "${CONTAINER}" 2>&1 | grep -q "Nacos started successfully" || \
     curl -sf -o /dev/null "http://127.0.0.1:${PORT}/nacos/"; then READY=1; break; fi
  sleep 3
done
[ "${READY}" = "1" ] || { echo "Nacos 启动超时，最近日志:"; docker logs "${CONTAINER}" --tail 40 2>&1 || true; exit 1; }

echo "=== Nacos 节点就绪: ${SELF_IP}:${PORT}/nacos/ ==="
echo "控制台: http://${SELF_IP}:${PORT}/nacos/  账号 nacos / ${CONSOLE_PASS}"
echo "gRPC 端口: ${GRPC_PORT}/$((${GRPC_PORT}+1))（host 直通）"
echo "NACOS_SERVERS: ${NACOS_SERVERS}"
echo "数据库: ${MYSQL_HOST}:${DB_PORT}/${DB_NAME}  账号 ${DB_USER} / ${DB_PASS}（权限限定在 ${DB_NAME}.*）"
echo "compose: ${COMPOSE}（改后 docker compose -f ${COMPOSE} up -d 生效）"
