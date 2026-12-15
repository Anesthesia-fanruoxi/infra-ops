#!/bin/bash
set -e

command -v docker &>/dev/null || { echo "未检测到 Docker，请先执行「安装 Docker」模板"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板（含 compose-plugin）"; exit 1; }

# ==== 参数 ====
CLIENT_PORT="{{client_port}}"
HOME_DIR="{{home_dir}}"
IMAGE="{{image}}"
CONTAINER=zookeeper

# ==== 共享网络 ====
NET=middleware_net
docker network inspect "${NET}" &>/dev/null || docker network create "${NET}"

mkdir -p "${HOME_DIR}/data" "${HOME_DIR}/datalog"

# ==== 生成 compose 文件 ====
cat > "${HOME_DIR}/compose.yml" <<'YAMLEOF'
name: zookeeper
services:
  zookeeper:
    image: {{image}}
    container_name: zookeeper
    restart: always
    ports:
      - "{{client_port}}:2181"
    environment:
      ZOO_MY_ID: "1"
      ZOO_SERVERS: "server.1=0.0.0.0:2888:3888;2181"
      # ZK 3.5+ 四字命令默认白名单只有 srvr；不放行 mntr 时服务端会直接关闭连接、
      # 不返回任何内容，下面的就绪探测必然空等到超时。这里显式放行健康检查所需命令。
      ZOO_4LW_COMMANDS_WHITELIST: "srvr,ruok,mntr"
    volumes:
      - {{home_dir}}/data:/data
      - {{home_dir}}/datalog:/datalog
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

# ==== 等待就绪（四字命令 mntr 探测） ====
# mntr 输出为「Tab 分隔」的键值对（如 zk_server_state<TAB>standalone），不是 key=value；
# 且单节点模式的状态是 standalone，不是 leader/follower。镜像内不保证有 nc，
# 故优先用 bash 的 /dev/tcp，失败再退回 nc（官方镜像基于 Debian，两者至少有一个可用）。
zk_probe() {
  docker exec "${CONTAINER}" bash -c 'exec 3<>/dev/tcp/127.0.0.1/2181 && printf "mntr\n" >&3 && timeout 3 cat <&3' 2>/dev/null \
    || docker exec "${CONTAINER}" sh -c 'echo mntr | nc -w 2 127.0.0.1 2181' 2>/dev/null
}

READY=0
for _ in $(seq 1 15); do
  if zk_probe | grep -q '^zk_server_state[[:space:]]'; then
    READY=1; break
  fi
  sleep 2
done
if [ "${READY}" != "1" ]; then
  echo "Zookeeper 启动超时，最近日志:"
  docker logs "${CONTAINER}" --tail 30 2>&1 || true
  echo "排查：docker exec ${CONTAINER} bash -c 'exec 3<>/dev/tcp/127.0.0.1/2181 && printf \"mntr\\n\" >&3 && cat <&3'"
  echo "      若返回空，多为 4lw.commands.whitelist 未放行 mntr（zoo.cfg / ZOO_4LW_COMMANDS_WHITELIST）"
  exit 1
fi

echo "Zookeeper 已就绪: {{__ip}}:${CLIENT_PORT}（数据目录 ${HOME_DIR}/data）"
echo "compose 文件: ${HOME_DIR}/compose.yml（改参数后 docker compose -f ${HOME_DIR}/compose.yml up -d 生效）"