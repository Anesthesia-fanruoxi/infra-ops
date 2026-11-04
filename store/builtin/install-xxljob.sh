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
ADMIN_PASSWORD="{{admin_password}}"
ACCESS_TOKEN="{{access_token}}"
PORT="{{port}}"
HOME_DIR="{{home_dir}}"
IMAGE="{{image}}"
CONTAINER=xxl-job-admin

# 地址与端口由平台一处拆分（api/shared.ApplyMySQLConn）：{{db_host}} 是裸主机，{{db_port}} 是端口。
# 脚本不再解析 host[:port] —— 每个脚本各拆一遍，拆漏一步就会拼出 ip:3306:3306。
DB_PORT="{{db_port}}"
[ -n "${MYSQL_HOST}" ] || { echo "MySQL 地址不合法（db_host 为空）：请选择 MySQL 连接或填写地址"; exit 1; }
[ -n "${ADMIN_PASSWORD}" ] || { echo "请填写控制台登录密码 admin_password"; exit 1; }
case "${ADMIN_PASSWORD}${DB_PASS}${ACCESS_TOKEN}" in *"'"*) echo "密码 / Token 不能包含单引号"; exit 1;; esac

[ -n "${DB_PASS}" ] || DB_PASS="$(head -c 24 /dev/urandom | md5sum | cut -c1-20)"

# compose 的 ${xxx} 会被 compose 自己做变量插值，值里的 $ 必须翻倍转义
esc_compose() { printf "%s" "${1//\$/\$\$}"; }
DB_PASS_C="$(esc_compose "${DB_PASS}")"
JDBC="jdbc:mysql://${MYSQL_HOST}:${DB_PORT}/xxl_job?useUnicode=true&characterEncoding=UTF-8&useSSL=false&serverTimezone=Asia/Shanghai&allowPublicKeyRetrieval=true"

# ==== 共享网络 ====
NET=middleware_net
docker network inspect "${NET}" &>/dev/null || docker network create "${NET}"

# ==== MySQL 初始化（复用平台已有 MySQL：建库建账号 + 官方表结构）====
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
      timeout 300 docker pull "${MYSQL_CLIENT_IMAGE}" >/dev/null 2>/tmp/xxljob_db_pull.err
    else
      docker pull "${MYSQL_CLIENT_IMAGE}" >/dev/null 2>/tmp/xxljob_db_pull.err
    fi || {
      echo "[MySQL] 拉取 ${MYSQL_CLIENT_IMAGE} 失败或超时，原始错误："
      tail -5 /tmp/xxljob_db_pull.err 2>/dev/null || true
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
# /dev/tcp 的 connect 不受 sleep 控制：SYN 被丢弃时会阻塞到内核超时（分钟级）。
wait_db() {
  for i in $(seq 1 "$1"); do
    if command -v timeout >/dev/null 2>&1; then
      timeout 3 bash -c "echo > /dev/tcp/${MYSQL_HOST}/${DB_PORT}" >/dev/null 2>&1 && return 0
    else
      (echo > "/dev/tcp/${MYSQL_HOST}/${DB_PORT}") >/dev/null 2>&1 && return 0
    fi
    echo "[MySQL] 第 ${i}/${1} 次连接 ${MYSQL_HOST}:${DB_PORT} 失败，2s 后重试 ..."
    sleep 2
  done
  return 1
}

echo "校验 MySQL ${MYSQL_HOST}:${DB_PORT} ..."
wait_db 10 || { echo "无法连接 MySQL ${MYSQL_HOST}:${DB_PORT}，请确认地址、网络与防火墙"; exit 1; }

mkdir -p "${HOME_DIR}/applogs"
cat > "${HOME_DIR}/xxl-job-schema.sql" <<'SQLEOF'
@@XXLJOB_SQL@@
SQLEOF

echo "初始化数据库 xxl_job（建库建账号 + 表结构，已初始化则跳过）..."
echo "[DB] 查询 information_schema 判断 xxl_job_user 是否存在（管理员 ${DB_ADMIN_USER}@${MYSQL_HOST}:${DB_PORT}）..."
# 不再 2>/dev/null 兜成 0：查询失败会被误判成"未初始化"，后续只留下一个无上下文的退出码。
if ! HAS_TABLE=$(db_exec -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='xxl_job' AND table_name='xxl_job_user'" 2>/tmp/xxljob_db_probe.err); then
  echo "[DB] 查询 information_schema 失败，mysql 原始报错："
  tail -5 /tmp/xxljob_db_probe.err 2>/dev/null || true
  echo "     排查方向：管理员账号 ${DB_ADMIN_USER} 能否从本机登录、密码是否正确、是否有 information_schema 读权限"
  exit 1
fi
HAS_TABLE=$(printf '%s' "${HAS_TABLE}" | tr -dc '0-9')
echo "[DB] xxl_job_user 存在标记 = ${HAS_TABLE:-空}（1=已初始化，0=未初始化）"
FIRST_INIT=0
if [ "${HAS_TABLE}" != "1" ]; then
  FIRST_INIT=1
  echo "[DB] 导入官方表结构 xxl-job-schema.sql（$(wc -l < "${HOME_DIR}/xxl-job-schema.sql") 行）..."
  db_exec < "${HOME_DIR}/xxl-job-schema.sql" || { echo "[DB] 导入表结构失败，见上方 mysql 报错"; exit 1; }
  echo "[DB] 表结构导入完成"
else
  echo "[DB] xxl_job 库已初始化，跳过导表"
fi
echo "[DB] 创建/更新应用账号 ${DB_USER} 并授予 xxl_job.* ..."
db_exec -e "CREATE USER IF NOT EXISTS '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}'; ALTER USER '${DB_USER}'@'%' IDENTIFIED BY '${DB_PASS}'; GRANT ALL PRIVILEGES ON xxl_job.* TO '${DB_USER}'@'%'; FLUSH PRIVILEGES;" \
  || { echo "[DB] 创建应用账号或授权失败，见上方 mysql 报错"; exit 1; }
if [ "${FIRST_INIT}" = "1" ]; then
  # 控制台 admin 账号密码（库里存 md5；只在首次初始化时改，重跑不会重置密码）
  db_exec -e "UPDATE \`xxl_job\`.xxl_job_user SET password=MD5('${ADMIN_PASSWORD}') WHERE username='admin';" \
    || { echo "[DB] 设置控制台 admin 密码失败，见上方 mysql 报错"; exit 1; }
fi

# ==== 生成 compose 文件 ====
cat > "${HOME_DIR}/compose.yml" <<YAMLEOF
name: xxl-job
services:
  xxl-job-admin:
    image: ${IMAGE}
    container_name: ${CONTAINER}
    restart: always
    ports:
      - "${PORT}:8080"
    environment:
      PARAMS: >-
        --spring.datasource.url=${JDBC}
        --spring.datasource.username=${DB_USER}
        --spring.datasource.password=${DB_PASS_C}
        --xxl.job.accessToken=${ACCESS_TOKEN}
    volumes:
      - ${HOME_DIR}/applogs:/xxl-job-admin/applogs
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

# ==== 等待就绪（端口连通） ====
READY=0
for _ in $(seq 1 45); do
  if [ "$(docker inspect -f '{{.State.Running}}' "${CONTAINER}" 2>/dev/null)" = "true" ] && (echo > "/dev/tcp/127.0.0.1/${PORT}") >/dev/null 2>&1; then
    READY=1; break
  fi
  sleep 2
done
if [ "${READY}" != "1" ]; then
  echo "XXL-JOB 启动超时，最近日志:"
  docker logs "${CONTAINER}" --tail 40 2>&1 || true
  exit 1
fi

echo "XXL-JOB 已就绪: http://{{__ip}}:${PORT}/xxl-job-admin（账号 admin / ${ADMIN_PASSWORD}）"
if [ -n "${ACCESS_TOKEN}" ]; then
  echo "执行器 accessToken: ${ACCESS_TOKEN}（执行器侧需配置一致）"
fi
echo "数据库: ${MYSQL_HOST}:${DB_PORT}/xxl_job  账号 ${DB_USER} / ${DB_PASS}（权限限定在 xxl_job.*）"
