#!/bin/bash
set -e

command -v docker &>/dev/null || { echo "未检测到 Docker，请先执行「安装 Docker」模板"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板（含 compose-plugin）"; exit 1; }

# ==== 参数 ====
MYSQL_HOST="{{db_host}}"
DB_ADMIN_USER="{{db_admin_user}}"
DB_ADMIN_PASSWORD="{{db_admin_password}}"
DB_USER="{{db_username}}"
DB_PASS="{{db_password}}"
CONFIG_PORT="{{config_port}}"
ADMIN_PORT="{{admin_port}}"
PORTAL_PORT="{{portal_port}}"
HOME_DIR="{{home_dir}}"
IMAGE_CONFIG="{{image_config}}"
IMAGE_ADMIN="{{image_admin}}"
IMAGE_PORTAL="{{image_portal}}"
JAVA_OPTS="{{java_opts}}"
DEPLOY_PORTAL="{{deploy_portal}}"

# Portal 开关只认 yes/no：历史任务里没有该变量时会渲染成空（或字面量），一律按「部署」处理
case "${DEPLOY_PORTAL}" in
  ""|*"{"*) DEPLOY_PORTAL=yes;;
  yes|no) ;;
  *) echo "「同时部署 Portal」只支持 yes/no，当前值：${DEPLOY_PORTAL}"; exit 1;;
esac

# 地址与端口由平台一处拆分（api/shared.ApplyMySQLConn）：{{db_host}} 是裸主机，{{db_port}} 是端口。
# 脚本不再解析 host[:port] —— 每个脚本各拆一遍，拆漏一步就会拼出 ip:3306:3306。
DB_PORT="{{db_port}}"
[ -n "${MYSQL_HOST}" ] || { echo "MySQL 地址不合法（db_host 为空）：请选择 MySQL 连接或填写地址"; exit 1; }
case "${DB_PASS}" in *"'"*) echo "数据库密码不能包含单引号"; exit 1;; esac

[ -n "${DB_PASS}" ] || DB_PASS="$(head -c 24 /dev/urandom | md5sum | cut -c1-20)"

# compose 的 ${xxx} 会被 compose 自己做变量插值，值里的 $ 必须翻倍转义
esc_compose() { printf "%s" "${1//\$/\$\$}"; }
DB_PASS_C="$(esc_compose "${DB_PASS}")"
# allowPublicKeyRetrieval：MySQL 8 默认 caching_sha2_password，在 useSSL=false 下
# 如果不允许取公钥，认证阶段就会失败，Spring 侧表现成 Hibernate 拿不到 dialect（误导性极强）。
JDBC="jdbc:mysql://${MYSQL_HOST}:${DB_PORT}/ApolloConfigDB?characterEncoding=utf8&useSSL=false&serverTimezone=Asia/Shanghai&allowPublicKeyRetrieval=true"
# Portal 用的是全局唯一的 ApolloPortalDB（一套 Portal 管理多环境），与每环境一套的 ApolloConfigDB 不同库
PORTAL_JDBC="jdbc:mysql://${MYSQL_HOST}:${DB_PORT}/ApolloPortalDB?characterEncoding=utf8&useSSL=false&serverTimezone=Asia/Shanghai&allowPublicKeyRetrieval=true"

# ==== 共享网络 ====
NET=middleware_net
docker network inspect "${NET}" &>/dev/null || docker network create "${NET}"

# ==== MySQL 初始化（复用平台已有 MySQL：建 ApolloConfigDB + 应用账号 + 官方表结构）====
# 客户端镜像可由任务参数覆盖（hub 模式下平台会改写成内网仓库地址，避免每台机器出网拉 500MB）
MYSQL_CLIENT_IMAGE="{{client_image}}"
# 兜底：历史任务参数里没有该隐藏变量时会渲染成字面量，退回官方镜像而不是拿它当镜像名
case "${MYSQL_CLIENT_IMAGE}" in ""|*"{{"*) MYSQL_CLIENT_IMAGE="mysql:8.0";; esac
# 客户端镜像缺失时显式拉取并打日志：docker run 的隐式拉取全程无输出，
# 网络不通时会静默挂几分钟，看起来和"卡死"完全一样。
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
      timeout 300 docker pull "${MYSQL_CLIENT_IMAGE}" >/dev/null 2>/tmp/apollo_db_pull.err
    else
      docker pull "${MYSQL_CLIENT_IMAGE}" >/dev/null 2>/tmp/apollo_db_pull.err
    fi || {
      echo "[MySQL] 拉取 ${MYSQL_CLIENT_IMAGE} 失败或超时，原始错误："
      tail -5 /tmp/apollo_db_pull.err 2>/dev/null || true
      echo "        处理：给目标机装 mysql 客户端（yum install -y mysql / mariadb），或提前 docker pull ${MYSQL_CLIENT_IMAGE}"
      exit 1
    }
    echo "[MySQL] 客户端镜像就绪"
  fi
fi
# --connect-timeout：MySQL 端口通但握手不响应时，客户端默认会等很久（同样是"静默卡住"）
db_exec() {
  if command -v mysql >/dev/null 2>&1; then
    MYSQL_PWD="${DB_ADMIN_PASSWORD}" mysql --connect-timeout=10 \
      -h"${MYSQL_HOST}" -P"${DB_PORT}" -u"${DB_ADMIN_USER}" "$@"
  else
    docker run --rm -i --network host -e MYSQL_PWD="${DB_ADMIN_PASSWORD}" "${MYSQL_CLIENT_IMAGE}" \
      mysql --connect-timeout=10 -h"${MYSQL_HOST}" -P"${DB_PORT}" -u"${DB_ADMIN_USER}" "$@"
  fi
}
# /dev/tcp 的 connect 不受 sleep 控制：SYN 被丢弃时会阻塞到内核超时（分钟级）。
# 用 timeout 兜住单次探测，保证 10 次×2s 的退避节奏真的是 20s。
wait_tcp() {
  for i in $(seq 1 "$1"); do
    if command -v timeout >/dev/null 2>&1; then
      timeout 3 bash -c "echo > /dev/tcp/${2}/${3}" >/dev/null 2>&1 && return 0
    else
      (echo > "/dev/tcp/${2}/${3}") >/dev/null 2>&1 && return 0
    fi
    echo "[MySQL] 第 ${i}/${1} 次连接 ${2}:${3} 失败，2s 后重试 ..."
    sleep 2
  done
  return 1
}

echo "校验 MySQL ${MYSQL_HOST}:${DB_PORT} ..."
wait_tcp 10 "${MYSQL_HOST}" "${DB_PORT}" || { echo "无法连接 MySQL ${MYSQL_HOST}:${DB_PORT}，请确认地址、网络与防火墙"; exit 1; }
echo "[MySQL] ${MYSQL_HOST}:${DB_PORT} TCP 可达"

mkdir -p "${HOME_DIR}/logs-config" "${HOME_DIR}/logs-admin" "${HOME_DIR}/logs-portal"
cat > "${HOME_DIR}/apollo-configdb.sql" <<'SQLEOF'
@@APOLLO_SQL@@
SQLEOF

echo "初始化 ApolloConfigDB（建库建账号 + 官方表结构，已初始化则跳过）..."
echo "[DB] 查询 information_schema 判断 ServerConfig 表是否存在（管理员 ${DB_ADMIN_USER}@${MYSQL_HOST}:${DB_PORT}）..."
# 不再 2>/dev/null 兜成 0：查询失败（账号/密码/权限/网络）会被误判成"未初始化"，
# 接着去建库导表，最终只留下一个没有上下文的退出码。
if ! HAS_TABLE=$(db_exec -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='ApolloConfigDB' AND table_name='ServerConfig'" 2>/tmp/apollo_db_probe.err); then
  echo "[DB] 查询 information_schema 失败，mysql 原始报错："
  tail -5 /tmp/apollo_db_probe.err 2>/dev/null || true
  echo "     排查方向：管理员账号 ${DB_ADMIN_USER} 能否从本机登录、密码是否正确、账号是否有 information_schema 读权限"
  exit 1
fi
HAS_TABLE=$(printf '%s' "${HAS_TABLE}" | tr -dc '0-9')
echo "[DB] ServerConfig 存在标记 = ${HAS_TABLE:-空}（1=已初始化，0=未初始化）"
if [ "${HAS_TABLE}" != "1" ]; then
  echo "[DB] 创建数据库 ApolloConfigDB（utf8mb4）..."
  db_exec -e "CREATE DATABASE IF NOT EXISTS ApolloConfigDB DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;" \
    || { echo "[DB] 建库失败，见上方 mysql 报错"; exit 1; }
  echo "[DB] 导入官方表结构 apollo-configdb.sql（$(wc -l < "${HOME_DIR}/apollo-configdb.sql") 行）..."
  db_exec -D ApolloConfigDB < "${HOME_DIR}/apollo-configdb.sql" \
    || { echo "[DB] 导入表结构失败，见上方 mysql 报错"; exit 1; }
  echo "[DB] 表结构导入完成"
else
  echo "[DB] ApolloConfigDB 已初始化，跳过建库与导表"
fi
echo "[DB] 创建/更新应用账号 ${DB_USER} 并授予 ApolloConfigDB.* ..."
# ALTER USER 是关键：CREATE USER IF NOT EXISTS 对已存在的账号不会改密码，
# 重跑时新生成的密码就与库里旧密码不一致 → 容器认证失败（同样表现为 Hibernate dialect 报错）。
db_exec -e "CREATE USER IF NOT EXISTS '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}'; ALTER USER '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}'; GRANT ALL PRIVILEGES ON ApolloConfigDB.* TO '${DB_USER}'@'%'; FLUSH PRIVILEGES;" \
  || { echo "[DB] 创建应用账号或授权失败，见上方 mysql 报错"; exit 1; }
echo "[DB] 应用账号 ${DB_USER} 就绪（权限限定 ApolloConfigDB.*）"

# ==== ApolloPortalDB（可选）：Portal 的库 ====
# 与 ApolloConfigDB 不同：Portal 全局只需一套库，它管理多个环境的 Config/Admin。
if [ "${DEPLOY_PORTAL}" = "yes" ]; then
  cat > "${HOME_DIR}/apollo-portaldb.sql" <<'SQLEOF'
@@APOLLO_PORTAL_SQL@@
SQLEOF

  echo "初始化 ApolloPortalDB（建库 + 官方表结构，已初始化则跳过）..."
  if ! HAS_PORTAL_TABLE=$(db_exec -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='ApolloPortalDB' AND table_name='ServerConfig'" 2>/tmp/apollo_portal_db_probe.err); then
    echo "[DB] 查询 ApolloPortalDB 的 information_schema 失败，mysql 原始报错："
    tail -5 /tmp/apollo_portal_db_probe.err 2>/dev/null || true
    echo "     排查方向：管理员账号 ${DB_ADMIN_USER} 能否从本机登录、密码是否正确、账号是否有 information_schema 读权限"
    exit 1
  fi
  HAS_PORTAL_TABLE=$(printf '%s' "${HAS_PORTAL_TABLE}" | tr -dc '0-9')
  echo "[DB] ApolloPortalDB ServerConfig 存在标记 = ${HAS_PORTAL_TABLE:-空}（1=已初始化，0=未初始化）"
  if [ "${HAS_PORTAL_TABLE}" != "1" ]; then
    echo "[DB] 创建数据库 ApolloPortalDB（utf8mb4）..."
    db_exec -e "CREATE DATABASE IF NOT EXISTS ApolloPortalDB DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;" \
      || { echo "[DB] 建库失败，见上方 mysql 报错"; exit 1; }
    echo "[DB] 导入官方表结构 apollo-portaldb.sql（$(wc -l < "${HOME_DIR}/apollo-portaldb.sql") 行）..."
    db_exec -D ApolloPortalDB < "${HOME_DIR}/apollo-portaldb.sql" \
      || { echo "[DB] 导入 ApolloPortalDB 表结构失败，见上方 mysql 报错"; exit 1; }
    echo "[DB] ApolloPortalDB 表结构导入完成（默认管理员 apollo / admin）"
  else
    echo "[DB] ApolloPortalDB 已初始化，跳过建库与导表"
  fi
  echo "[DB] 授予应用账号 ${DB_USER} 对 ApolloPortalDB.* 的权限 ..."
  db_exec -e "GRANT ALL PRIVILEGES ON ApolloPortalDB.* TO '${DB_USER}'@'%'; FLUSH PRIVILEGES;" \
    || { echo "[DB] 授权 ApolloPortalDB.* 失败，见上方 mysql 报错"; exit 1; }

  # Portal 靠 ServerConfig 找各环境的 ConfigService：apollo.portal.envs 是环境列表（大小写不敏感），
  # apollo.portal.meta.servers 的 key 必须大写。用 INSERT ... ON DUPLICATE KEY UPDATE，
  # 不用 UPDATE：缺行时 UPDATE 静默 0 行，Portal 起来后环境列表全空，排查成本极高。
  # 重跑时这里会把 meta 地址刷成当前主机 IP + Config 端口，换机/改端口不会留下旧地址。
  echo "[DB] 写入 Portal 环境列表与 Meta 地址（dev → http://{{__ip}}:${CONFIG_PORT}）..."
  db_exec -D ApolloPortalDB -e "
INSERT INTO \`ServerConfig\` (\`Key\`,\`Value\`,\`Comment\`) VALUES
  ('apollo.portal.envs','dev','可支持的环境列表'),
  ('apollo.portal.meta.servers','{\"DEV\":\"http://{{__ip}}:${CONFIG_PORT}\"}','各环境Meta Service列表')
ON DUPLICATE KEY UPDATE \`Value\`=VALUES(\`Value\`);" \
    || { echo "[DB] 写入 Portal ServerConfig 失败，见上方 mysql 报错"; exit 1; }
  echo "[DB] Portal 环境配置就绪（apollo.portal.envs=dev）"
fi

# ==== 生成 compose 文件（Config + Admin + Portal 同一份 compose，容器名互连，不需要填 Config 地址）====
cat > "${HOME_DIR}/compose.yml" <<YAMLEOF
name: apollo
services:
  apollo-configservice:
    image: ${IMAGE_CONFIG}
    container_name: apollo-configservice
    restart: always
    ports:
      - "${CONFIG_PORT}:8080"
    environment:
      SPRING_DATASOURCE_URL: "${JDBC}"
      SPRING_DATASOURCE_USERNAME: ${DB_USER}
      SPRING_DATASOURCE_PASSWORD: ${DB_PASS_C}
      # 容器内注册的是内网 IP，必须显式指定对外注册地址，否则客户端 / Admin 连不上
      EUREKA_INSTANCE_IP_ADDRESS: {{__ip}}
      EUREKA_INSTANCE_HOME_PAGE_URL: "http://{{__ip}}:${CONFIG_PORT}"
      JAVA_OPTS: "${JAVA_OPTS}"
    volumes:
      - ${HOME_DIR}/logs-config:/opt/logs
    networks:
      - middleware_net

  apollo-adminservice:
    image: ${IMAGE_ADMIN}
    container_name: apollo-adminservice
    restart: always
    depends_on:
      - apollo-configservice
    ports:
      - "${ADMIN_PORT}:8090"
    environment:
      SPRING_DATASOURCE_URL: "${JDBC}"
      SPRING_DATASOURCE_USERNAME: ${DB_USER}
      SPRING_DATASOURCE_PASSWORD: ${DB_PASS_C}
      # 走 middleware_net 内部的容器名直连 Config 内置的 Eureka
      EUREKA_CLIENT_SERVICE_URL_DEFAULTZONE: "http://apollo-configservice:8080/eureka/"
      EUREKA_INSTANCE_IP_ADDRESS: {{__ip}}
      EUREKA_INSTANCE_HOME_PAGE_URL: "http://{{__ip}}:${ADMIN_PORT}"
      JAVA_OPTS: "${JAVA_OPTS}"
    volumes:
      - ${HOME_DIR}/logs-admin:/opt/logs
    networks:
      - middleware_net
YAMLEOF

# Portal 用独立的 ApolloPortalDB；meta 走宿主机 IP（容器内经 middleware_net 也能到，但用对外地址
# 与客户端口径一致，换网络模式时不会失效）。APOLLO_PORTAL_ENVS=dev 与上面的 ServerConfig 对齐。
if [ "${DEPLOY_PORTAL}" = "yes" ]; then
cat >> "${HOME_DIR}/compose.yml" <<YAMLEOF

  apollo-portal:
    image: ${IMAGE_PORTAL}
    container_name: apollo-portal
    restart: always
    depends_on:
      - apollo-configservice
    ports:
      - "${PORTAL_PORT}:8070"
    environment:
      SPRING_DATASOURCE_URL: "${PORTAL_JDBC}"
      SPRING_DATASOURCE_USERNAME: ${DB_USER}
      SPRING_DATASOURCE_PASSWORD: ${DB_PASS_C}
      APOLLO_PORTAL_ENVS: "dev"
      DEV_META: "http://{{__ip}}:${CONFIG_PORT}"
      JAVA_OPTS: "${JAVA_OPTS}"
    volumes:
      - ${HOME_DIR}/logs-portal:/opt/logs
    networks:
      - middleware_net
YAMLEOF
fi

cat >> "${HOME_DIR}/compose.yml" <<YAMLEOF

networks:
  middleware_net:
    external: true
YAMLEOF

# ==== 拉取并启动 ====
PULL_IMAGES="${IMAGE_CONFIG} ${IMAGE_ADMIN}"
if [ "${DEPLOY_PORTAL}" = "yes" ]; then
  PULL_IMAGES="${PULL_IMAGES} ${IMAGE_PORTAL}"
fi
echo "拉取镜像 ${PULL_IMAGES}（已有层会复用）"
docker compose -f "${HOME_DIR}/compose.yml" pull
# compose 的端口冲突报错是底层 daemon 文案（Bind for 0.0.0.0:8090 failed），
# 这里补一段"谁占着端口"的现场，省得再去翻 docker ps / ss。
if ! docker compose -f "${HOME_DIR}/compose.yml" up -d; then
  echo "[错误] 容器启动失败，端口占用情况："
  USED_PORTS="${CONFIG_PORT} ${ADMIN_PORT}"
  if [ "${DEPLOY_PORTAL}" = "yes" ]; then
    USED_PORTS="${USED_PORTS} ${PORTAL_PORT}"
  fi
  for p in ${USED_PORTS}; do
    echo "  ---- 端口 ${p} ----"
    if command -v ss >/dev/null 2>&1; then
      ss -lntp 2>/dev/null | awk -v p="$p" 'NR==1 || $4 ~ (":" p "$")' || true
    fi
    docker ps --format '  {{.Names}}  {{.Ports}}' 2>/dev/null | grep -- ":$p->" || echo "  （没有运行中的容器映射该端口）"
  done
  echo "  处理：停掉占用端口的容器/进程（docker rm -f <容器> 或 systemctl stop <服务>）后重跑，或在向导里改端口"
  exit 1
fi

# ==== 等待就绪（先 Config 再 Admin；Admin 靠 Spring Cloud 重试注册，Config 起来后会自动连上）====
wait_svc() {
  local name="$1" port="$2" secs="$3"
  for _ in $(seq 1 "${secs}"); do
    if [ "$(docker inspect -f '{{.State.Running}}' "${name}" 2>/dev/null)" = "true" ] && (echo > "/dev/tcp/127.0.0.1/${port}") >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  return 1
}

if ! wait_svc apollo-configservice "${CONFIG_PORT}" 60; then
  echo "Apollo ConfigService 启动超时，最近日志:"
  docker logs apollo-configservice --tail 40 2>&1 || true
  exit 1
fi
if ! wait_svc apollo-adminservice "${ADMIN_PORT}" 60; then
  echo "Apollo AdminService 启动超时，最近日志:"
  docker logs apollo-adminservice --tail 40 2>&1 || true
  exit 1
fi
# Portal 是 Spring Boot + 数据库 + 前端资源，首次启动比 Config/Admin 慢，给 180s
if [ "${DEPLOY_PORTAL}" = "yes" ]; then
  if ! wait_svc apollo-portal "${PORTAL_PORT}" 90; then
    echo "Apollo Portal 启动超时，最近日志:"
    docker logs apollo-portal --tail 40 2>&1 || true
    echo "  常见原因：ApolloPortalDB 连接不通、Java 堆不足（调大 JVM 参数后重跑）"
    exit 1
  fi
fi

echo "Apollo 已就绪:"
echo "  ConfigService  http://{{__ip}}:${CONFIG_PORT}   （Eureka: http://{{__ip}}:${CONFIG_PORT}/eureka/）"
echo "  AdminService   http://{{__ip}}:${ADMIN_PORT}"
if [ "${DEPLOY_PORTAL}" = "yes" ]; then
  echo "  Portal         http://{{__ip}}:${PORTAL_PORT}   默认账号 apollo / admin（首次登录后请在「管理员工具」改密）"
fi
echo "客户端接入: apollo.meta=http://{{__ip}}:${CONFIG_PORT}"
echo "数据库: ${MYSQL_HOST}:${DB_PORT}/ApolloConfigDB  账号 ${DB_USER} / ${DB_PASS}（权限限定在 ApolloConfigDB.*）"
if [ "${DEPLOY_PORTAL}" = "yes" ]; then
  echo "        ${MYSQL_HOST}:${DB_PORT}/ApolloPortalDB  同一账号，权限限定在 ApolloConfigDB.* / ApolloPortalDB.*"
fi
