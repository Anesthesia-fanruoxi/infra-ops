#!/bin/bash
set -e

command -v docker &>/dev/null || { echo "未检测到 Docker，请先执行「安装 Docker」模板"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板（含 compose-plugin）"; exit 1; }

# ==== 参数 ====
REGISTRY_TYPE="{{registry_type}}"
EUREKA_URL="{{eureka_url}}"
NACOS_ADDR="{{nacos_addr}}"
NACOS_NAMESPACE="{{nacos_namespace}}"
NACOS_USERNAME="{{nacos_username}}"
NACOS_PASSWORD="{{nacos_password}}"
STORE_MODE="{{store_mode}}"
MYSQL_HOST="{{db_host}}"
DB_ADMIN_USER="{{db_admin_user}}"
DB_ADMIN_PASSWORD="{{db_admin_password}}"
DB_USER="{{db_username}}"
DB_PASS="{{db_password}}"
CONSOLE_USER="{{console_user}}"
CONSOLE_PASSWORD="{{console_password}}"
PORT="{{port}}"
CONSOLE_PORT="{{console_port}}"
HOME_DIR="{{home_dir}}"
IMAGE="{{image}}"
JAVA_OPTS="{{java_opts}}"
CONTAINER=seata-server

# 地址与端口由平台一处拆分（api/shared.ApplyMySQLConn）：{{db_host}} 是裸主机，{{db_port}} 是端口。
# 脚本不再解析 host[:port] —— 每个脚本各拆一遍，拆漏一步就会拼出 ip:3306:3306。
DB_PORT="{{db_port}}"

case "${REGISTRY_TYPE}" in eureka|nacos) ;; *) echo "registry_type 只支持 eureka / nacos"; exit 1;; esac
case "${STORE_MODE}" in db|file) ;; *) echo "store_mode 只支持 db / file"; exit 1;; esac
case "${CONSOLE_PASSWORD}${DB_PASS}${NACOS_PASSWORD}" in *[\"\\]*) echo "密码不能包含双引号或反斜杠"; exit 1;; esac
[ -n "${CONSOLE_USER}" ] && [ -n "${CONSOLE_PASSWORD}" ] || { echo "控制台账号密码不能为空"; exit 1; }

EUREKA_URL="${EUREKA_URL%/}"
NACOS_ADDR="${NACOS_ADDR%/}"

if [ "${REGISTRY_TYPE}" = "eureka" ] && [ -z "${EUREKA_URL}" ]; then
  echo "选择 Eureka 时必须填写地址 eureka_url（如 http://1.2.3.4:8761）"; exit 1
fi
if [ "${REGISTRY_TYPE}" = "nacos" ] && [ -z "${NACOS_ADDR}" ]; then
  echo "选择 Nacos 时必须填写地址 nacos_addr（如 1.2.3.4:8848）"; exit 1
fi
if [ "${STORE_MODE}" = "db" ]; then
  [ -n "${MYSQL_HOST}" ] || { echo "选择 MySQL 存储时必须填写 MySQL 地址 db_host（或选平台连接）"; exit 1; }
  case "${DB_PASS}" in *"'"*) echo "数据库密码不能包含单引号"; exit 1;; esac
  [ -n "${DB_PASS}" ] || DB_PASS="$(head -c 24 /dev/urandom | md5sum | cut -c1-20)"
fi

# ==== 共享网络 ====
NET=middleware_net
docker network inspect "${NET}" &>/dev/null || docker network create "${NET}"

# /dev/tcp 的 connect 不受 sleep 控制：SYN 被丢弃时会阻塞到内核超时（分钟级）。
# 用 timeout 兜住单次探测，并逐次打印失败，避免整段静默。
wait_tcp() {
  for i in $(seq 1 "$1"); do
    if command -v timeout >/dev/null 2>&1; then
      timeout 3 bash -c "echo > /dev/tcp/${2}/${3}" >/dev/null 2>&1 && return 0
    else
      (echo > "/dev/tcp/${2}/${3}") >/dev/null 2>&1 && return 0
    fi
    echo "[NET] 第 ${i}/${1} 次连接 ${2}:${3} 失败，2s 后重试 ..."
    sleep 2
  done
  return 1
}

# ==== 注册中心连通性预检（地址填了却连不上，不如当场报错）====
if [ "${REGISTRY_TYPE}" = "eureka" ]; then
  EUREKA_HOSTPORT="${EUREKA_URL#http://}"; EUREKA_HOSTPORT="${EUREKA_HOSTPORT#https://}"; EUREKA_HOSTPORT="${EUREKA_HOSTPORT%%/*}"
  EUREKA_HOST="${EUREKA_HOSTPORT%%:*}"; EUREKA_PORT="8761"
  case "${EUREKA_HOSTPORT}" in *:*) EUREKA_PORT="${EUREKA_HOSTPORT##*:}";; esac
  echo "校验 Eureka ${EUREKA_HOST}:${EUREKA_PORT} ..."
  wait_tcp 10 "${EUREKA_HOST}" "${EUREKA_PORT}" || { echo "无法连接 Eureka ${EUREKA_HOST}:${EUREKA_PORT}，请先部署「Eureka 注册中心」或检查地址"; exit 1; }
else
  NACOS_HOST="${NACOS_ADDR%%:*}"; NACOS_PORT="8848"
  case "${NACOS_ADDR}" in *:*) NACOS_PORT="${NACOS_ADDR##*:}";; esac
  echo "校验 Nacos ${NACOS_HOST}:${NACOS_PORT} ..."
  wait_tcp 10 "${NACOS_HOST}" "${NACOS_PORT}" || { echo "无法连接 Nacos ${NACOS_HOST}:${NACOS_PORT}，请先部署「Nacos」或检查地址"; exit 1; }
  # Nacos 2.x 客户端走 gRPC（主端口 +1000），一起探一下，免得服务起来了注册不上
  if ! wait_tcp 5 "${NACOS_HOST}" "$((NACOS_PORT + 1000))"; then
    echo "提示: Nacos gRPC 端口 $((NACOS_PORT + 1000)) 不可达，Seata 2.x 可能注册失败（检查防火墙/端口映射）"
  fi
fi

# ==== DB 存储初始化（store_mode=db 才读 MySQL）====
# 客户端镜像可由任务参数覆盖（hub 模式下平台会改写成内网仓库地址，避免每台机器出网拉 500MB）
MYSQL_CLIENT_IMAGE="{{client_image}}"
# 兜底：历史任务参数里没有该隐藏变量时会渲染成字面量，退回官方镜像而不是拿它当镜像名
case "${MYSQL_CLIENT_IMAGE}" in ""|*"{{"*) MYSQL_CLIENT_IMAGE="mysql:8.0";; esac
# 客户端镜像缺失时显式拉取并打日志：docker run 的隐式拉取全程无输出，网络不通会静默挂住。
if command -v mysql >/dev/null 2>&1; then
  echo "[MySQL] 使用宿主机 mysql 客户端执行 SQL"
else
  echo "[MySQL] 宿主机未安装 mysql 客户端，改用临时容器 ${MYSQL_CLIENT_IMAGE} 执行 SQL"
  echo "[MySQL] 镜像可在「设置 → 部署执行 → MySQL 客户端镜像」统一配置；拉不动时改成内网仓库地址，或给目标机装 mysql 客户端"
  if docker image inspect "${MYSQL_CLIENT_IMAGE}" >/dev/null 2>&1; then
    echo "[MySQL] 复用本地已有镜像 ${MYSQL_CLIENT_IMAGE}"
  else
    echo "[MySQL] 本地缺少该镜像，开始拉取（首次较慢，网络不通会停在这里；最多等 300s）..."
    if command -v timeout >/dev/null 2>&1; then
      timeout 300 docker pull "${MYSQL_CLIENT_IMAGE}" >/dev/null 2>/tmp/seata_db_pull.err
    else
      docker pull "${MYSQL_CLIENT_IMAGE}" >/dev/null 2>/tmp/seata_db_pull.err
    fi || {
      echo "[MySQL] 拉取 ${MYSQL_CLIENT_IMAGE} 失败或超时，原始错误："
      tail -5 /tmp/seata_db_pull.err 2>/dev/null || true
      echo "        处理：给目标机装 mysql 客户端（yum install -y mysql / mariadb），或提前 docker pull ${MYSQL_CLIENT_IMAGE}"
      exit 1
    }
    echo "[MySQL] 客户端镜像就绪"
  fi
fi
db_exec() {
  if command -v mysql >/dev/null 2>&1; then
    MYSQL_PWD="${DB_ADMIN_PASSWORD}" mysql --connect-timeout=10 \
      -h"${MYSQL_HOST}" -P"${DB_PORT}" -u"${DB_ADMIN_USER}" "$@"
  else
    docker run --rm -i --network host -e MYSQL_PWD="${DB_ADMIN_PASSWORD}" "${MYSQL_CLIENT_IMAGE}" \
      mysql --connect-timeout=10 -h"${MYSQL_HOST}" -P"${DB_PORT}" -u"${DB_ADMIN_USER}" "$@"
  fi
}

DB_BLOCK=""
if [ "${STORE_MODE}" = "db" ]; then
  echo "校验 MySQL ${MYSQL_HOST}:${DB_PORT} ..."
  wait_tcp 10 "${MYSQL_HOST}" "${DB_PORT}" || { echo "无法连接 MySQL ${MYSQL_HOST}:${DB_PORT}，请确认地址、网络与防火墙"; exit 1; }
  cat > "${HOME_DIR}/seata-schema.sql" <<'SQLEOF'
@@SEATA_SQL@@
SQLEOF
  echo "初始化数据库 seata（建库建账号 + 官方表结构，已初始化则跳过）..."
  echo "[DB] 查询 information_schema 判断 global_table 是否存在（管理员 ${DB_ADMIN_USER}@${MYSQL_HOST}:${DB_PORT}）..."
  # 不再 2>/dev/null 兜成 0：查询失败会被误判成"未初始化"，后续只留下一个无上下文的退出码。
  if ! HAS_TABLE=$(db_exec -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='seata' AND table_name='global_table'" 2>/tmp/seata_db_probe.err); then
    echo "[DB] 查询 information_schema 失败，mysql 原始报错："
    tail -5 /tmp/seata_db_probe.err 2>/dev/null || true
    echo "     排查方向：管理员账号 ${DB_ADMIN_USER} 能否从本机登录、密码是否正确、是否有 information_schema 读权限"
    exit 1
  fi
  HAS_TABLE=$(printf '%s' "${HAS_TABLE}" | tr -dc '0-9')
  echo "[DB] global_table 存在标记 = ${HAS_TABLE:-空}（1=已初始化，0=未初始化）"
  if [ "${HAS_TABLE}" != "1" ]; then
    echo "[DB] 创建数据库 seata（utf8mb4）并导入官方表结构（$(wc -l < "${HOME_DIR}/seata-schema.sql") 行）..."
    db_exec -e "CREATE DATABASE IF NOT EXISTS seata DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;" \
      || { echo "[DB] 建库失败，见上方 mysql 报错"; exit 1; }
    (echo "USE seata;"; cat "${HOME_DIR}/seata-schema.sql") | db_exec \
      || { echo "[DB] 导入表结构失败，见上方 mysql 报错"; exit 1; }
    echo "[DB] 表结构导入完成"
  else
    echo "[DB] seata 库已初始化，跳过建库与导表"
  fi
  echo "[DB] 创建/更新应用账号 ${DB_USER} 并授予 seata.* ..."
  db_exec -e "CREATE USER IF NOT EXISTS '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}'; ALTER USER '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}'; GRANT ALL PRIVILEGES ON seata.* TO '${DB_USER}'@'%'; FLUSH PRIVILEGES;" \
    || { echo "[DB] 创建应用账号或授权失败，见上方 mysql 报错"; exit 1; }
  DB_BLOCK="    db:
      datasource: druid
      db-type: mysql
      driver-class-name: com.mysql.cj.jdbc.Driver
      url: jdbc:mysql://${MYSQL_HOST}:${DB_PORT}/seata?useUnicode=true&characterEncoding=utf8&useSSL=false&serverTimezone=Asia/Shanghai&allowPublicKeyRetrieval=true
      user: ${DB_USER}
      password: ${DB_PASS}"
fi

# ==== 注册中心配置块（Eureka / Nacos 二选一）====
if [ "${REGISTRY_TYPE}" = "eureka" ]; then
  REGISTRY_BLOCK="    type: eureka
    eureka:
      service-url: ${EUREKA_URL}
      application: seata-server
      weight: 1"
else
  REGISTRY_BLOCK="    type: nacos
    nacos:
      application: seata-server
      server-addr: ${NACOS_ADDR}
      namespace: \"${NACOS_NAMESPACE}\"
      group: SEATA_GROUP
      cluster: default
      username: ${NACOS_USERNAME}
      password: ${NACOS_PASSWORD}"
fi

# ==== 生成配置与 compose 文件 ====
mkdir -p "${HOME_DIR}/config" "${HOME_DIR}/logs"
cat > "${HOME_DIR}/config/application.yml" <<YAMLEOF
server:
  port: 7091

spring:
  application:
    name: seata-server

console:
  user:
    username: ${CONSOLE_USER}
    password: ${CONSOLE_PASSWORD}

seata:
  config:
    type: file
  registry:
${REGISTRY_BLOCK}
  store:
    mode: ${STORE_MODE}
${DB_BLOCK}
  server:
    service-port: 8091
YAMLEOF

cat > "${HOME_DIR}/compose.yml" <<YAMLEOF
name: seata
services:
  seata-server:
    image: ${IMAGE}
    container_name: ${CONTAINER}
    restart: always
    ports:
      - "${PORT}:8091"
      - "${CONSOLE_PORT}:7091"
    environment:
      JAVA_OPTS: "${JAVA_OPTS}"
    volumes:
      - ${HOME_DIR}/config/application.yml:/seata-server/resources/application.yml
      - ${HOME_DIR}/logs:/root/logs/seata
    networks:
      - middleware_net

networks:
  middleware_net:
    external: true
YAMLEOF

# ==== 拉取并启动 ====
echo "拉取镜像 ${IMAGE}"
docker compose -f "${HOME_DIR}/compose.yml" pull
docker compose -f "${HOME_DIR}/compose.yml" up -d

# ==== 等待就绪 ====
READY=0
for _ in $(seq 1 45); do
  if [ "$(docker inspect -f '{{.State.Running}}' "${CONTAINER}" 2>/dev/null)" = "true" ] && (echo > "/dev/tcp/127.0.0.1/${PORT}") >/dev/null 2>&1; then
    READY=1; break
  fi
  sleep 2
done
if [ "${READY}" != "1" ]; then
  echo "Seata 启动超时，最近日志:"
  docker logs "${CONTAINER}" --tail 40 2>&1 || true
  exit 1
fi

echo "Seata 已就绪: 事务端口 {{__ip}}:${PORT}  控制台 http://{{__ip}}:${CONSOLE_PORT}（账号 ${CONSOLE_USER} / ${CONSOLE_PASSWORD}）"
echo "注册中心: ${REGISTRY_TYPE}  存储模式: ${STORE_MODE}"
if [ "${STORE_MODE}" = "db" ]; then
  echo "数据库: ${MYSQL_HOST}:${DB_PORT}/seata  账号 ${DB_USER} / ${DB_PASS}（权限限定在 seata.*）"
fi
exit 0
