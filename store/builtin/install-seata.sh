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
SECRET_KEY="{{security_secret_key}}"
# 留空即用官方默认密钥（与镜像内置配置一致，客户端不配置时也是这个值）；
# 历史任务没有该变量时会渲染成字面量 {{...}}，同样退回默认值。
case "${SECRET_KEY}" in ""|*"{{"*) SECRET_KEY="SeataSecretKey0c382ef121d778043159209298fd40bf3850a017";; esac
PORT="{{port}}"
CONSOLE_PORT="{{console_port}}"
HOME_DIR="{{home_dir}}"
IMAGE="{{image}}"
JAVA_OPTS="{{java_opts}}"
# 注册中心里登记的 IP（Seata 的 ContainerHelper 读环境变量 SEATA_IP）。
# 不指定时 Seata 取容器自己的网卡地址（172.x），同一 bridge 网络里能用，
# 但宿主机或别的机器上的客户端「发现了也连不上」；留空即用目标机 IP。
REGISTRY_IP="{{registry_ip}}"
case "${REGISTRY_IP}" in ""|*"{{"*) REGISTRY_IP="{{__ip}}";; esac
# 极端情况：引擎没注入 __ip 时清空，交给 Seata 自己取地址，别把字面量写进 SEATA_IP
case "${REGISTRY_IP}" in *"{{"*) REGISTRY_IP="";; esac
CONTAINER=seata-server

# 地址与端口由平台一处拆分（api/shared.ApplyMySQLConn）：{{db_host}} 是裸主机，{{db_port}} 是端口。
# 脚本不再解析 host[:port] —— 每个脚本各拆一遍，拆漏一步就会拼出 ip:3306:3306。
DB_PORT="{{db_port}}"

case "${REGISTRY_TYPE}" in eureka|nacos) ;; *) echo "registry_type 只支持 eureka / nacos"; exit 1;; esac
case "${STORE_MODE}" in db|file) ;; *) echo "store_mode 只支持 db / file"; exit 1;; esac
case "${CONSOLE_PASSWORD}${DB_PASS}${NACOS_PASSWORD}" in *[\"\\]*) echo "密码不能包含双引号或反斜杠"; exit 1;; esac
[ -n "${CONSOLE_USER}" ] && [ -n "${CONSOLE_PASSWORD}" ] || { echo "控制台账号密码不能为空"; exit 1; }
# 密钥要原样写进 YAML 的明文标量，引号/反斜杠会破坏格式；空值则 seata 启动直接报占位符无法解析
case "${SECRET_KEY}" in ""|*[\"\\]*) echo "安全密钥不能为空，且不能包含双引号或反斜杠"; exit 1;; esac
# 注册 IP 留空表示用目标机 IP（上面已回退）；写成回环地址等于让客户端去连它自己
if [ -n "${REGISTRY_IP}" ]; then
  case "${REGISTRY_IP}" in
    127.*|0.0.0.0) echo "对外注册 IP 不能是 127.x / 0.0.0.0：注册进注册中心后其他机器连不上"; exit 1;;
    *[!0-9.]*) echo "对外注册 IP 必须是 IPv4 地址，如 192.168.6.80"; exit 1;;
  esac
fi

EUREKA_URL="${EUREKA_URL%/}"
NACOS_ADDR="${NACOS_ADDR%/}"

# ==== 容器视角的地址归一 ====
# 容器里的 127.0.0.1 / localhost 是容器自己，宿主机上的 Eureka / Nacos / MySQL 一律访问不到。
# 而下面的 wait_tcp 预检是在宿主机上跑的（能通），所以这类错误不会在部署阶段暴露，
# 只会在容器起来之后表现为「注册失败」「连不上数据库」——实测 Eureka 就是这么被坑的。
HOST_IP="{{__ip}}"
fix_loopback() {
  # $1=当前值 $2=变量名（仅用于提示）; 命中回环则换成宿主机 IP，提示走 stderr 不污染取值
  local v="$1" name="$2" n
  case "${v}" in *127.0.0.1*|*localhost*|*0.0.0.0*) ;; *) printf '%s' "${v}"; return 0;; esac
  n="${v//127.0.0.1/${HOST_IP}}"
  n="${n//localhost/${HOST_IP}}"
  n="${n//0.0.0.0/${HOST_IP}}"
  [ "${n}" = "${v}" ] || echo "[地址] ${name}=${v} 是回环地址，容器内不可达，自动换成宿主机 IP：${n}" >&2
  printf '%s' "${n}"
}
if [ -n "${HOST_IP}" ]; then
  EUREKA_URL="$(fix_loopback "${EUREKA_URL}" eureka_url)"
  NACOS_ADDR="$(fix_loopback "${NACOS_ADDR}" nacos_addr)"
  MYSQL_HOST="$(fix_loopback "${MYSQL_HOST}" db_host)"
fi

# Eureka：Seata 把这个值原样塞给 Netflix 客户端（eureka.serviceUrl.default），
# 必须是带协议的完整地址；客户端请求的是 {service-url}/apps/，缺 /eureka 会 404（表现为注册失败）。
# 拼错的代价是「服务起来了但注册不上」，没有明显报错，所以在这里一次补齐。
if [ -n "${EUREKA_URL}" ]; then
  case "${EUREKA_URL}" in *://*) ;; *) EUREKA_URL="http://${EUREKA_URL}";; esac
  case "${EUREKA_URL}" in */eureka|*/eureka/) ;; *) EUREKA_URL="${EUREKA_URL%/}/eureka/";; esac
fi

if [ "${REGISTRY_TYPE}" = "eureka" ] && [ -z "${EUREKA_URL}" ]; then
  echo "选择 Eureka 时必须填写地址 eureka_url（如 http://1.2.3.4:8761）"; exit 1
fi
# Nacos 的 server-addr 只认 host:port：带上 http:// 或路径（控制台地址整段粘过来）会注册失败
case "${NACOS_ADDR}" in *://*) NACOS_ADDR="${NACOS_ADDR#*://}";; esac
NACOS_ADDR="${NACOS_ADDR%%/*}"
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
  # 主目录必须提前建：下面要把官方表结构落到 ${HOME_DIR}/seata-schema.sql，
  # 而原先只在 compose 之前 mkdir，新机器上目录不存在会直接 "No such file or directory"。
  mkdir -p "${HOME_DIR}"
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

# seata-server 的 ServerRunner 直接注入 logging.file.path，缺这个键启动即
# "Could not resolve placeholder" 退出；路径须与 compose 里 logs 的容器侧挂载点一致。
logging:
  file:
    path: /root/logs/seata

console:
  user:
    username: ${CONSOLE_USER}
    password: ${CONSOLE_PASSWORD}

seata:
  config:
    type: file
  registry:
${REGISTRY_BLOCK}
  # Seata 2.x 的控制台鉴权（JwtTokenUtils 注入 seata.security.secretKey）强依赖这个键：
  # 整份 application.yml 覆盖镜像内置配置后，少了这一段启动即
  # "Could not resolve placeholder 'seata.security.secretKey'" 退出（Tomcat 已起、随后 cancel refresh）。
  # 值沿用官方默认；客户端没配时也用它，两端一致才能握手，改动后控制台需重新登录。
  security:
    secretKey: ${SECRET_KEY}
    tokenValidityInMilliseconds: 1800000
    ignore:
      urls: /,/**/*.css,/**/*.js,/**/*.html,/**/*.map,/**/*.svg,/**/*.png,/**/*.jpeg,/**/*.ico,/api/v1/auth/login,/version.json,/error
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
      # 注册中心里登记这个地址；不设时 Seata 会登记容器内网 IP（172.x），
      # 同 bridge 网络的客户端能用，宿主机/其他机器上的客户端发现了也连不上。
      SEATA_IP: "${REGISTRY_IP}"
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

# 就绪只代表 8091 端口通了：注册中心连不上时服务照样起得来，只是日志刷 registration failed、
# 客户端永远发现不了它。不把这种情况当"部署成功"糊过去，至少留一条明确提示。
if docker logs "${CONTAINER}" 2>&1 | grep -qiE "registration failed|register fail|failed to register|nacos.*(fail|error)"; then
  echo "警告: Seata 已启动，但日志里出现注册失败 —— 请确认注册中心地址能从容器内访问（宿主机上 curl 通 ≠ 容器内通）"
  if [ "${REGISTRY_TYPE}" = "eureka" ]; then
    echo "      当前 eureka: ${EUREKA_URL}（容器在 bridge 网络里，回环地址与宿主机 localhost 都不行）"
  else
    echo "      当前 nacos: ${NACOS_ADDR}"
  fi
fi

echo "Seata 已就绪: 事务端口 {{__ip}}:${PORT}  控制台 http://{{__ip}}:${CONSOLE_PORT}（账号 ${CONSOLE_USER} / ${CONSOLE_PASSWORD}）"
echo "注册中心: ${REGISTRY_TYPE}  对外注册地址: ${REGISTRY_IP:-容器自动获取}:${PORT}  存储模式: ${STORE_MODE}"
if [ "${STORE_MODE}" = "db" ]; then
  echo "数据库: ${MYSQL_HOST}:${DB_PORT}/seata  账号 ${DB_USER} / ${DB_PASS}（权限限定在 seata.*）"
fi
exit 0
