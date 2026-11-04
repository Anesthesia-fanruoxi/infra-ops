#!/bin/bash
set -e

# K8s 版 Redis：在控制面节点生成 manifest.yaml 并 apply，目录按「假根/命名空间/应用名」固定落位。
# 与 docker 版共用同一套变量渲染/配置覆盖/日志链路，差别只在产物是 K8s 清单而非 compose。
#
# 访问入口两档，避免 NodePort 冲突：
#   expose=yes  → NodePort（node_port 留空则由集群自动分配 30000-32767）
#   expose=no   → 仅 ClusterIP，只在集群内可达，不占用任何主机端口

# ==== 参数 ====
ROOT_DIR="{{root_dir}}"
NS="{{namespace}}"
APP="{{app_name}}"
IMAGE="{{image}}"
PASSWORD="{{password}}"
STORAGE="{{storage}}"
EXPOSE="{{expose}}"
NODE_PORT="{{node_port}}"
REQ_CPU="{{req_cpu}}"
REQ_MEM="{{req_mem}}"
LIMIT_MEM="{{limit_mem}}"

# ==== 前置检查 ====
command -v kubectl &>/dev/null || { echo "未检测到 kubectl，请先执行「K8s · 安装客户端」模板"; exit 1; }
kubectl cluster-info &>/dev/null || { echo "kubectl 无法连接集群，请检查 kubeconfig（/etc/kubernetes/admin.conf 或 ~/.kube/config）"; exit 1; }
[ -n "${PASSWORD}" ] || { echo "访问密码不能为空"; exit 1; }
case "${PASSWORD}" in *$'\n'*) echo "密码不能包含换行符"; exit 1 ;; esac

case "${EXPOSE}" in
  yes|no) ;;
  "") EXPOSE="yes" ;;
  *) echo "expose 只能是 yes 或 no，当前值: ${EXPOSE}"; exit 1 ;;
esac

APP_DIR="${ROOT_DIR}/${NS}/${APP}"
mkdir -p "${APP_DIR}/configs"
cd "${APP_DIR}"
echo "工作目录: ${APP_DIR}"

# ==== 配置文件：锚点内是默认内容，用户自定义会整段替换 ====
if [ -f configs/redis.conf ]; then
  cp configs/redis.conf "configs/redis.conf.bak.$(date +%s)"
  echo "已备份原有 redis.conf"
fi
# __DEPLOY_CONF__ redis_conf
cat > configs/redis.conf <<'EOF'
appendonly yes
appendfsync everysec
dir /data
save 900 1
save 300 10
EOF
# __DEPLOY_CONF_END__ redis_conf

# ==== 命名空间（幂等） ====
kubectl create namespace "${NS}" --dry-run=client -o yaml | kubectl apply -f -

# ==== ConfigMap / Secret：从本地文件生成，不把密码写进 manifest ====
kubectl -n "${NS}" create configmap "${APP}-conf" \
  --from-file=redis.conf=./configs/redis.conf \
  --dry-run=client -o yaml | kubectl apply -f -

kubectl -n "${NS}" create secret generic "${APP}-secret" \
  --from-literal=password="${PASSWORD}" \
  --dry-run=client -o yaml | kubectl apply -f -

# ==== 工作负载清单（固定部分）====
# storage_class 留空时生成 `storageClassName:`（YAML null）→ 走集群默认 StorageClass。
cat > manifest.yaml <<'YAML'
apiVersion: v1
kind: Service
metadata:
  name: {{app_name}}-headless
  namespace: {{namespace}}
  labels:
    app: {{app_name}}
spec:
  clusterIP: None
  selector:
    app: {{app_name}}
  ports:
    - name: redis
      port: 6379
      targetPort: 6379
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: {{app_name}}
  namespace: {{namespace}}
spec:
  serviceName: {{app_name}}-headless
  replicas: 1
  selector:
    matchLabels:
      app: {{app_name}}
  template:
    metadata:
      labels:
        app: {{app_name}}
    spec:
      containers:
        - name: redis
          image: {{image}}
          imagePullPolicy: IfNotPresent
          command:
            - sh
            - -c
            - exec redis-server /etc/redis/redis.conf --requirepass "$(REDIS_PASSWORD)"
          env:
            - name: REDIS_PASSWORD
              valueFrom:
                secretKeyRef:
                  name: {{app_name}}-secret
                  key: password
          ports:
            - name: redis
              containerPort: 6379
          readinessProbe:
            exec:
              command:
                - sh
                - -c
                - redis-cli -a "$REDIS_PASSWORD" --no-auth-warning ping | grep -q PONG
            initialDelaySeconds: 5
            periodSeconds: 5
          livenessProbe:
            tcpSocket:
              port: 6379
            initialDelaySeconds: 20
            periodSeconds: 10
          resources:
            requests:
              cpu: {{req_cpu}}
              memory: {{req_mem}}
            limits:
              memory: {{limit_mem}}
          volumeMounts:
            - name: data
              mountPath: /data
            - name: conf
              mountPath: /etc/redis
              readOnly: true
      volumes:
        - name: conf
          configMap:
            name: {{app_name}}-conf
  volumeClaimTemplates:
    - metadata:
        name: data
      spec:
        accessModes:
          - ReadWriteOnce
        storageClassName: {{storage_class}}
        resources:
          requests:
            storage: {{storage}}
YAML

# ==== 访问入口（按 expose 动态追加）====
# NodePort 段要按变量拼装，用 unquoted heredoc 单独追加；
# 前面那段含 $(REDIS_PASSWORD) 的必须保持 quoted，否则会被 shell 提前展开。
if [ "${EXPOSE}" = "yes" ]; then
  SVC_TYPE="NodePort"
  if [ -n "${NODE_PORT}" ]; then
    NP_LINE="      nodePort: ${NODE_PORT}"
  else
    NP_LINE="      # nodePort 未指定：由集群在 30000-32767 内自动分配"
  fi
else
  SVC_TYPE="ClusterIP"
  NP_LINE=""
fi

cat >> manifest.yaml <<YAML
---
apiVersion: v1
kind: Service
metadata:
  name: ${APP}
  namespace: ${NS}
  labels:
    app: ${APP}
spec:
  type: ${SVC_TYPE}
  selector:
    app: ${APP}
  ports:
    - name: redis
      port: 6379
      targetPort: 6379
${NP_LINE}
YAML

kubectl apply -f manifest.yaml

# ==== 等待就绪 ====
echo "等待 StatefulSet ${APP} 就绪（最多 300s）..."
if ! kubectl -n "${NS}" rollout status statefulset/"${APP}" --timeout=300s; then
  echo "就绪超时，最近事件与 Pod 状态："
  kubectl -n "${NS}" get pods -l app="${APP}" -o wide || true
  kubectl -n "${NS}" describe pod -l app="${APP}" 2>/dev/null | tail -40 || true
  exit 1
fi

# ==== 回采访问地址：自动分配的 NodePort 只有 apply 之后才知道，写进 endpoint.txt 便于随时查 ====
NODE_IP=$(kubectl get nodes -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}' 2>/dev/null || true)
[ -n "${NODE_IP}" ] || NODE_IP="{{__ip}}"

if [ "${EXPOSE}" = "yes" ]; then
  ACTUAL_PORT=$(kubectl -n "${NS}" get svc "${APP}" -o jsonpath='{.spec.ports[0].nodePort}' 2>/dev/null || true)
  echo "${NODE_IP}:${ACTUAL_PORT}" > endpoint.txt
  echo "Redis 已就绪（NodePort）: ${NODE_IP}:${ACTUAL_PORT}"
  if [ -n "${NODE_PORT}" ]; then
    echo "端口来源: 手动指定 ${NODE_PORT}"
  else
    echo "端口来源: 集群自动分配（实际端口见上行地址）"
  fi
  echo "地址已写入 ${APP_DIR}/endpoint.txt"
else
  DNS="${APP}.${NS}.svc.cluster.local:6379"
  echo "${DNS}" > endpoint.txt
  echo "Redis 已就绪（ClusterIP，仅集群内可达）: ${DNS}"
  echo "如需对外暴露，把 expose 改为 yes 重跑本模板即可（数据盘保留）"
fi

echo "清单目录: ${APP_DIR}/manifest.yaml（改完 kubectl apply -f manifest.yaml 即可，无需本工具）"
echo "配置文件: ${APP_DIR}/configs/redis.conf（改完重跑本模板，或自行更新 ConfigMap）"
