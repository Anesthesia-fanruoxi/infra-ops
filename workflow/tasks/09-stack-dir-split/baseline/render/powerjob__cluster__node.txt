#!/bin/bash
set -e

# PowerJob 集群节点部署脚本（host 网络，指定首节点）：
#   - 数据库必须是**已有的 MySQL**：脚本不创建 MySQL 实例，只读取连接地址；
#     库（powerjob）与应用账号由脚本自动创建并授权（幂等），表结构由首个 server
#     启动时自动建（JPA ddl），使用者不需要预先建库、建用户、跑 SQL。
#   - 每个节点部署一个 powerjob-server，经 JDBC 连接同一个 MySQL（对等集群，worker 连任一节点即可）
#   - host 网络，控制台 7700 / akka 10086 等端口直通宿主机
#   - 全部服务收敛进单一 compose 文件 ${HOME_DIR}/compose.yml（只含 server 一个服务）。
#     历史版本曾在首节点自建 mysql 容器（powerjob-mysql）；本版本不再创建，
#     检测到旧容器只提示、不删除，避免误伤仍在使用的数据目录。
# 模板参数: {{image}} {{db_host}} {{db_admin_user}} {{db_admin_password}} {{db_username}}
#          {{db_password}} {{home_dir}} {{akka_port}} {{server_port}} {{image_registry}}
# 内置变量: {{__ip}} {{__seq}} {{__role}} {{__is_bootstrap}} {{__node_ips}} {{__master_ip}}

command -v docker &>/dev/null || { echo "未检测到 Docker"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板"; exit 1; }

# ==== 模板插值参数 ====
IMAGE="{{image}}"
DB_HOST="{{db_host}}"
DB_ADMIN_USER="{{db_admin_user}}"
DB_ADMIN_PASS="{{db_admin_password}}"
DB_USER="{{db_username}}"
DB_PASS="{{db_password}}"
HOME_DIR="{{home_dir}}"
IMAGE_REGISTRY="{{image_registry}}"
AKKA_PORT="{{akka_port}}"
SERVER_PORT="{{server_port}}"
SELF_IP="{{__ip}}"
SELF_ID="{{__seq}}"
ROLE="{{__role}}"
IS_BOOTSTRAP="{{__is_bootstrap}}"
NODE_IPS="{{__node_ips}}"
MASTER_IP="{{__master_ip}}"
CONTAINER="powerjob-server-${SELF_ID}"
LEGACY_MYSQL_CONTAINER="powerjob-mysql"
COMPOSE="${HOME_DIR}/compose.yml"
PROJECT="powerjob-node-${SELF_ID}"

[ -n "${IMAGE}" ] || IMAGE="powerjob/powerjob-server:latest"
[ -n "${DB_USER}" ] && [ -n "${DB_PASS}" ] || { echo "数据库用户名/密码不能为空（应由平台自动生成）"; exit 1; }
[ -n "${HOME_DIR}" ] || { echo "服务主目录不能为空"; exit 1; }
[ -n "${AKKA_PORT}" ] || AKKA_PORT=10086
[ -n "${SERVER_PORT}" ] || SERVER_PORT=7700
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
echo "使用已有 MySQL: ${MYSQL_HOST}:${DB_PORT}（库/账号由脚本自动创建并授权，表结构由首个 server 自动建）"

# 首节点：is_bootstrap 或 role=master 或 seq==1
if [ "${IS_BOOTSTRAP}" != "true" ] && [ "${ROLE}" = "master" ]; then IS_BOOTSTRAP="true"; fi
if [ "${IS_BOOTSTRAP}" != "true" ] && [ "${SELF_ID}" = "1" ]; then IS_BOOTSTRAP="true"; fi

# 执行 SQL 用的客户端镜像：宿主机没装 mysql 客户端时临时起一个。
# 选了私有仓库就走仓库前缀，避免内网机器拉不到官方镜像。
MYSQL_CLIENT_IMAGE="mysql:8.0"
if [ -n "${IMAGE_REGISTRY}" ]; then
  MYSQL_CLIENT_IMAGE="${IMAGE_REGISTRY%/}/mysql:8.0"
fi

# PowerJob 首个 server 首次启动会自动初始化表结构（JPA ddl + 内置权限），无需手工 SQL
JDBC_URL="jdbc:mysql://${MYSQL_HOST}:${DB_PORT}/powerjob?useUnicode=true&characterEncoding=UTF-8&serverTimezone=Asia/Shanghai&lower_case_table_names=1"

echo "=== PowerJob 节点: ${SELF_IP} (bootstrap=${IS_BOOTSTRAP}) 数据库=${MYSQL_HOST}:${DB_PORT} ==="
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

# 通用执行 SQL：宿主机有 mysql 客户端就直接用，没有才借临时容器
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

wait_db() { # wait_db <次数>
  for _ in $(seq 1 "$1"); do
    (echo > "/dev/tcp/${MYSQL_HOST}/${DB_PORT}") >/dev/null 2>&1 && return 0
    sleep 3
  done
  return 1
}

# ==== 迁移旧版 compose 文件（compose.yml.<seq> / mysql-compose.yml -> compose.yml） ====
for legacy in "${HOME_DIR}"/compose.yml.* "${HOME_DIR}/mysql-compose.yml"; do
  [ -f "${legacy}" ] || continue
  echo "检测到旧版 compose: ${legacy}，停止后删除（仅删编排文件，不动数据目录）"
  docker compose -f "${legacy}" down --remove-orphans &>/dev/null || true
  rm -f "${legacy}"
done

# ==== 旧版自建 MySQL：只提示，不动它 ====
if docker ps -a --format '{{.Names}}' | grep -qx "${LEGACY_MYSQL_CONTAINER}"; then
  echo "提示: 检测到旧版自建 MySQL 容器 ${LEGACY_MYSQL_CONTAINER}。本版本不再创建/管理它："
  echo "      · 若仍要使用它，请把 MySQL 地址填为本机 IP:3306；"
  echo "      · 若已迁移到外部库，确认无用后可手工执行 docker rm -f ${LEGACY_MYSQL_CONTAINER}（数据目录 ${HOME_DIR}/mysql-data 不受影响）。"
fi
migrate_old "${CONTAINER}"
adopt_own_project "${CONTAINER}"

# ================= 生成 compose 文件（只有 server 一个服务） =================
{
  echo "name: ${PROJECT}"
  echo "services:"
  cat <<YAMLEOF
  server:
    image: ${IMAGE}
    container_name: ${CONTAINER}
    restart: always
    network_mode: host
    environment:
      - JVMOPTIONS=-Xmx512m
      - PARAMS=--oms.mongodb.enable=false --spring.datasource.core.jdbc-url=${JDBC_URL} --spring.datasource.core.username=${DB_USER} --spring.datasource.core.password=${DB_PASS} --oms.local.remote-endpoint=${SELF_IP}:${AKKA_PORT}
    volumes:
      - ${HOME_DIR}/server-${SELF_ID}:/root/powerjob/server/
YAMLEOF
} > "${COMPOSE}"

echo "拉取镜像 ${IMAGE}"
docker compose -f "${COMPOSE}" pull

# ================= 数据库：建库 + 建应用账号（所有节点幂等执行） =================
# 表结构不在这里建：PowerJob server 启动时用 JPA ddl 自动创建，
# 首个节点先起来即可，其余节点连同一个库。
echo "校验 MySQL ${MYSQL_HOST}:${DB_PORT} ..."
wait_db 10 || { echo "无法连接 MySQL ${MYSQL_HOST}:${DB_PORT}，请确认地址、网络与防火墙"; exit 1; }

INIT_SQL="CREATE DATABASE IF NOT EXISTS \`powerjob\` DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE USER IF NOT EXISTS '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}';
ALTER USER '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}';
GRANT ALL PRIVILEGES ON \`powerjob\`.* TO '${DB_USER}'@'%';
FLUSH PRIVILEGES;"
if ! printf '%s\n' "${INIT_SQL}" | mysql_as "${DB_ADMIN_USER}" "${DB_ADMIN_PASS}" 2>/tmp/powerjob_db_init.err; then
  echo "建库/建账号失败（管理员 ${DB_ADMIN_USER}@${MYSQL_HOST}:${DB_PORT}）："
  tail -5 /tmp/powerjob_db_init.err 2>/dev/null || true
  exit 1
fi
echo "[MySQL] 库 powerjob 与账号 ${DB_USER} 已就绪（表结构由 server 启动时自动初始化）"

# lower_case_table_names：PowerJob 依赖小写表名，外部库若为 0（Linux 默认）可能启动异常
# 用 SHOW VARIABLES 取服务器参数（脚本里不允许出现资源注入占位符）
LCTN=$(mysql_as "${DB_ADMIN_USER}" "${DB_ADMIN_PASS}" -N -s -e "SHOW VARIABLES LIKE 'lower_case_table_names'" 2>/dev/null | tr -d '\r' | awk '{print $2}' | tail -1)
if [ -n "${LCTN}" ] && [ "${LCTN}" != "1" ]; then
  echo "[MySQL] 警告：外部 MySQL 的 lower_case_table_names=${LCTN}，PowerJob 建议为 1；若启动后报表不存在，请调整该服务器参数或改用大小写不敏感的表名配置"
fi

# ================= 部署 PowerJob server 节点 =================
docker compose -f "${COMPOSE}" up -d server

# ================= 就绪检查（控制台端口） =================
READY=0
for _ in $(seq 1 90); do
  if (echo > "/dev/tcp/${SELF_IP}/${SERVER_PORT}") >/dev/null 2>&1 || \
     docker logs "${CONTAINER}" 2>&1 | grep -qiE "Started.*Application|Tomcat started|successfully"; then READY=1; break; fi
  sleep 3
done
[ "${READY}" = "1" ] || { echo "PowerJob 启动超时，最近日志:"; docker logs "${CONTAINER}" --tail 50 2>&1 || true; exit 1; }
# 稍等 HTTP 完全就绪，供控制台访问
sleep 5

echo "=== PowerJob 节点就绪: ${SELF_IP}:${SERVER_PORT} ==="
echo "控制台: http://${SELF_IP}:${SERVER_PORT}/（默认账号 powerjob/powerjob123456）"
echo "Akka 端口: ${AKKA_PORT}（host 直通，供 worker 连接）"
echo "数据库: 已有 MySQL ${MYSQL_HOST}:${DB_PORT}/powerjob（用户 ${DB_USER}，权限限定在 powerjob.*）"
echo "compose: ${COMPOSE}（改后 docker compose -f ${COMPOSE} up -d 生效）"
