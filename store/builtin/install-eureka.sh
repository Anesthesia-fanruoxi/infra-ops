#!/bin/bash
set -e

command -v docker &>/dev/null || { echo "未检测到 Docker，请先执行「安装 Docker」模板"; exit 1; }
docker info &>/dev/null || { echo "docker 服务未运行"; exit 1; }
docker compose version &>/dev/null || { echo "未检测到 docker compose 插件，请先执行「安装 Docker」模板（含 compose-plugin）"; exit 1; }

# ==== 参数 ====
PORT="{{port}}"
HOME_DIR="{{home_dir}}"
IMAGE="{{image}}"
CONTAINER=eureka

# ==== 共享网络 ====
NET=middleware_net
docker network inspect "${NET}" &>/dev/null || docker network create "${NET}"

mkdir -p "${HOME_DIR}"

# ==== 生成 compose 文件 ====
# 单机 standalone：走镜像自带的 dev profile（hostname=localhost、不向自己注册、不拉注册表）。
# 注意：该镜像的 application.yml 里写的是
#   spring.profiles.active: ${ENVIRONMENT:dev}   # 有默认值
#   eureka.environment:    ${ENVIRONMENT}        # 没有默认值
# 不显式传 ENVIRONMENT 时 profile 会落到 dev，但 eureka.environment 解析占位符失败：
#   IllegalArgumentException: Could not resolve placeholder 'ENVIRONMENT'
# 该异常发生在后台线程 EurekaServerInitializerConfiguration 里并被吞掉，进程照样打印
# "Started EurekaApplication"，但 EurekaServerContext 从未初始化 → 控制台首页与 /eureka/apps
# 全部 500（NPE at EurekaController.getServerContext）。必须显式给 ENVIRONMENT。
cat > "${HOME_DIR}/compose.yml" <<'YAMLEOF'
name: eureka
services:
  eureka:
    image: {{image}}
    container_name: eureka
    restart: always
    ports:
      - "{{port}}:8761"
    environment:
      ENVIRONMENT: "dev"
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
# 端口通不代表上下文初始化完成（后台线程失败时端口照样监听），必须探测注册接口。
http_code() {
  exec 3<>"/dev/tcp/127.0.0.1/${PORT}" 2>/dev/null || return 1
  printf 'GET /eureka/apps HTTP/1.0\r\nHost: 127.0.0.1\r\nAccept: application/json\r\n\r\n' >&3
  read -r _ code _ <&3 || code=000
  exec 3<&- 3>&- 2>/dev/null || true
  echo "${code}"
}

READY=0
for _ in $(seq 1 45); do
  if [ "$(docker inspect -f '{{.State.Running}}' "${CONTAINER}" 2>/dev/null)" = "true" ] \
     && [ "$(http_code 2>/dev/null)" = "200" ]; then
    READY=1; break
  fi
  sleep 2
done

if [ "${READY}" != "1" ]; then
  echo "Eureka 启动超时（/eureka/apps 未返回 200），最近日志:"
  docker logs "${CONTAINER}" --tail 60 2>&1 || true
  if docker logs "${CONTAINER}" 2>&1 | grep -q "Cannot bootstrap eureka server"; then
    echo "提示: 日志出现 Cannot bootstrap eureka server，通常是环境变量缺失（本模板需 ENVIRONMENT）；上下文未初始化时首页与注册接口都会 500。"
  fi
  exit 1
fi

echo "Eureka 注册中心已就绪: http://{{__ip}}:${PORT}"
echo "服务接入: eureka.client.service-url.defaultZone=http://{{__ip}}:${PORT}/eureka/"
