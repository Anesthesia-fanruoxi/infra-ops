#!/bin/bash
set -e

command -v docker &>/dev/null || { echo "未检测到 Docker，请先执行「安装 Docker」模板"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板（含 compose-plugin）"; exit 1; }

# 部署 Nacos 单机版（MySQL 存储）：
#   数据库必须是**已有的 MySQL**：本模板不创建 MySQL 实例，只读取连接地址；
#   库（nacos）、应用账号、权限、表结构全部由脚本自动完成（幂等），
#   使用者不需要预先建库、建用户、跑 SQL。
# 模板参数: {{port}} {{grpc_port}} {{db_host}} {{db_admin_user}} {{db_admin_password}}
#          {{db_username}} {{db_password}} {{image}} {{home_dir}}

# ==== 参数 ====
PORT="{{port}}"
GRPC_PORT="{{grpc_port}}"
DB_HOST="{{db_host}}"
DB_ADMIN_USER="{{db_admin_user}}"
DB_ADMIN_PASS="{{db_admin_password}}"
DB_USER="{{db_username}}"
DB_PASS="{{db_password}}"
IMAGE="{{image}}"
CONTAINER=nacos
HOME_DIR="{{home_dir}}"

if [ -d "/data/middleware/nacos" ] && [ ! -d "${HOME_DIR}" ]; then
  echo "警告: 检测到旧版数据目录 /data/middleware/nacos，如需保留历史数据请先迁移到 ${HOME_DIR}，或将服务主目录填为旧路径"
fi

[ -n "${IMAGE}" ] || IMAGE="nacos/nacos-server:v2.1.0"
[ -n "${PORT}" ] || PORT=8848
[ -n "${GRPC_PORT}" ] || GRPC_PORT=9848
[ -n "${HOME_DIR}" ] || HOME_DIR="/data/nacos"
[ -n "${DB_USER}" ] || DB_USER="nacos"

# ==== 数据库：必须是已有 MySQL，不再假设同机 mysql 容器 ====
[ -n "${DB_HOST}" ] || {
  echo "必须指定 MySQL 地址（host[:port]）：本模板不会自动创建 MySQL 实例"; exit 1; }
[ -n "${DB_ADMIN_USER}" ] && [ -n "${DB_ADMIN_PASS}" ] || {
  echo "必须提供 MySQL 管理员账号与密码（db_admin_user / db_admin_password）：建库与建应用账号需要它"; exit 1; }

# 地址与端口由平台一处拆分（api/shared.ApplyMySQLConn）：{{db_host}} 是裸主机，{{db_port}} 是端口。
# 脚本不再解析 host[:port] —— 每个脚本各拆一遍，拆漏一步就会拼出 ip:3306:3306。
MYSQL_HOST="${DB_HOST}"
DB_PORT="{{db_port}}"
[ -n "${MYSQL_HOST}" ] || { echo "MySQL 地址不合法（db_host 为空）：请选择 MySQL 连接或填写地址"; exit 1; }

# 业务账号密码留空则自动生成：账号由脚本创建，密码只出现在本机 secrets.env 与脚本输出里
if [ -z "${DB_PASS}" ]; then
  DB_PASS="$(openssl rand -hex 16 2>/dev/null || head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-32)"
  echo "[MySQL] 未填写数据库密码，已自动生成"
fi

echo "使用已有 MySQL: ${MYSQL_HOST}:${DB_PORT}（库/账号/表结构由脚本自动创建并初始化）"

# ==== 执行 SQL：宿主机有 mysql 客户端就直接用，没有才借临时容器 ====
# 直接用客户端能省掉每次 docker run 的启动开销（外部库场景很常见）。
# 客户端镜像可由任务参数覆盖（hub 模式下平台会改写成内网仓库地址，避免每台机器出网拉 500MB）
MYSQL_CLIENT_IMAGE="{{client_image}}"
# 兜底：历史任务参数里没有该隐藏变量时会渲染成字面量，退回官方镜像而不是拿它当镜像名
case "${MYSQL_CLIENT_IMAGE}" in ""|*"{{"*) MYSQL_CLIENT_IMAGE="mysql:8.0";; esac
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
  echo "[MySQL] 镜像可在「设置 → 部署执行 → MySQL 客户端镜像」统一配置；拉不动时改成内网仓库地址，或给目标机装 mysql 客户端"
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

echo "校验 MySQL ${MYSQL_HOST}:${DB_PORT} ..."
wait_db 10 || { echo "无法连接 MySQL ${MYSQL_HOST}:${DB_PORT}，请确认地址、网络与防火墙"; exit 1; }

# ==== 建库 + 建应用账号（幂等） ====
INIT_SQL="CREATE DATABASE IF NOT EXISTS \`nacos\` DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE USER IF NOT EXISTS '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}';
ALTER USER '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}';
GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, ALTER, INDEX, REFERENCES ON \`nacos\`.* TO '${DB_USER}'@'%';
FLUSH PRIVILEGES;"
if ! printf '%s\n' "${INIT_SQL}" | mysql_as "${DB_ADMIN_USER}" "${DB_ADMIN_PASS}" 2>/tmp/nacos_db_init.err; then
  echo "建库/建账号失败（管理员 ${DB_ADMIN_USER}@${MYSQL_HOST}:${DB_PORT}）："
  tail -5 /tmp/nacos_db_init.err 2>/dev/null || true
  exit 1
fi
echo "[MySQL] 库 nacos 与账号 ${DB_USER} 已就绪（权限限定在 nacos.*）"

# ==== 表结构初始化（已存在完整表结构则跳过） ====
TABLE_COUNT=$(mysql_as "${DB_USER}" "${DB_PASS}" -N -s \
  -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='nacos'" 2>/dev/null | tr -d '\r' | tail -1)
[ -n "${TABLE_COUNT}" ] || TABLE_COUNT=0
if [ "${TABLE_COUNT}" -gt 5 ]; then
  echo "nacos 表结构已初始化（${TABLE_COUNT} 张表），跳过 SQL 导入"
else
  echo "初始化 nacos 表结构..."
  umask 077
  cat > /tmp/nacos_init.sql <<'NACOSQLEOF'
@@NACOS_SQL@@
NACOSQLEOF
  umask 022
  # schema 里不含建库/建用户语句（那些需要管理员权限，已在上一步用管理员完成），
  # 所以这里用业务账号导入：既完成初始化，也顺带验证这把账号的 DDL 权限够不够
  if mysql_as "${DB_USER}" "${DB_PASS}" -D nacos < /tmp/nacos_init.sql; then
    rm -f /tmp/nacos_init.sql
    echo "nacos 表结构初始化完成"
  else
    echo "SQL 导入失败，文件已保留: /tmp/nacos_init.sql"
    exit 1
  fi
fi

# ==== 敏感凭据落盘（env_file 不做插值，密码含 $ 等特殊字符也安全） ====
mkdir -p "${HOME_DIR}"
umask 077
printf 'MYSQL_SERVICE_PASSWORD=%s\n' "${DB_PASS}" > "${HOME_DIR}/secrets.env"
umask 022

# ==== 迁移旧版 docker run 容器 ====
if docker ps -a --format '{{.Names}}' | grep -qx "${CONTAINER}"; then
  PROJ="$(docker inspect --format='{{index .Config.Labels "com.docker.compose.project"}}' "${CONTAINER}" 2>/dev/null || true)"
  if [ -z "${PROJ}" ]; then
    echo "检测到旧版 docker run 容器，迁移为 compose 管理"
    docker rm -f "${CONTAINER}" &>/dev/null || true
  fi
fi

# ==== 生成 compose 文件（直连外部 MySQL，不再依赖 middleware_net 里的 mysql 容器） ====
cat > "${HOME_DIR}/compose.yml" <<YAMLEOF
name: nacos
services:
  nacos:
    image: {{image}}
    container_name: nacos
    restart: always
    ports:
      - "{{port}}:8848"
      - "{{grpc_port}}:9848"
    env_file:
      - secrets.env
    environment:
      - MODE=standalone
      - SPRING_DATASOURCE_PLATFORM=mysql
      - MYSQL_SERVICE_HOST=${MYSQL_HOST}
      - MYSQL_SERVICE_PORT=${DB_PORT}
      - MYSQL_SERVICE_USER=${DB_USER}
      - MYSQL_SERVICE_DB_NAME=nacos
YAMLEOF

# ==== 拉取并启动（compose 幂等：配置未变不动，变了自动 recreate） ====
echo "拉取镜像 ${IMAGE}"
docker compose -f "${HOME_DIR}/compose.yml" pull
docker compose -f "${HOME_DIR}/compose.yml" up -d

# ==== 等待控制台就绪 ====
READY=0
for _ in $(seq 1 45); do
  if docker exec "${CONTAINER}" curl -sf -o /dev/null "http://localhost:8848/nacos/"; then READY=1; break; fi
  sleep 2
done
if [ "${READY}" != "1" ]; then
  echo "Nacos 启动超时，最近日志:"
  docker logs "${CONTAINER}" --tail 30 2>&1 || true
  exit 1
fi

echo "Nacos 已就绪: http://{{__ip}}:${PORT}/nacos/（默认账号 nacos/nacos，gRPC 端口 ${GRPC_PORT}）"
echo "数据库: ${MYSQL_HOST}:${DB_PORT}/nacos  账号 ${DB_USER} / ${DB_PASS}（权限限定在 nacos.*）"
echo "compose 文件: ${HOME_DIR}/compose.yml（改参数后 docker compose -f ${HOME_DIR}/compose.yml up -d 生效）"
