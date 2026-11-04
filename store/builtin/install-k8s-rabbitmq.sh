#!/bin/bash
set -e

# K8s 版 RabbitMQ：StatefulSet + 可选 NodePort/ClusterIP。
# 双端口：5672（AMQP）与 15672（管理台）。node_port 只作用于 AMQP，管理台端口始终由集群分配，
# 两个实际端口都会写进 endpoint.txt。
#
# 说明：延迟队列插件（.ez）不在本模板内自动安装——K8s 里需要 initContainer 或镜像内置，
# 需要时另存为副本后在 initContainers 里加一步即可，其余部分不用改。

# ==== 参数 ====
ROOT_DIR="{{root_dir}}"
NS="{{namespace}}"
APP="{{app_name}}"
IMAGE="{{image}}"
MQ_USER="{{username}}"
MQ_PASS="{{password}}"
STORAGE="{{storage}}"
EXPOSE="{{expose}}"
NODE_PORT="{{node_port}}"
REQ_CPU="{{req_cpu}}"
REQ_MEM="{{req_mem}}"
LIMIT_MEM="{{limit_mem}}"

command -v kubectl &>/dev/null || { echo "未检测到 kubectl，请先执行「K8s · 安装客户端」模板"; exit 1; }
kubectl cluster-info &>/dev/null || { echo "kubectl 无法连接集群，请检查 kubeconfig"; exit 1; }
[ -n "${MQ_USER}" ] || { echo "管理员用户名不能为空"; exit 1; }
[ -n "${MQ_PASS}" ] || { echo "管理员密码不能为空"; exit 1; }
case "${MQ_PASS}" in *$'\n'*) echo "密码不能包含换行符"; exit 1 ;; esac
case "${EXPOSE}" in
  yes|no) ;;
  "") EXPOSE="yes" ;;
  *) echo "expose 只能是 yes 或 no，当前值: ${EXPOSE}"; exit 1 ;;
esac

APP_DIR="${ROOT_DIR}/${NS}/${APP}"
mkdir -p "${APP_DIR}/configs"
cd "${APP_DIR}"
echo "工作目录: ${APP_DIR}"

if [ -f configs/rabbitmq.conf ]; then
  cp configs/rabbitmq.conf "configs/rabbitmq.conf.bak.$(date +%s)"
  echo "已备份原有 rabbitmq.conf"
fi
# __DEPLOY_CONF__ rabbitmq_conf
cat > configs/rabbitmq.conf <<'EOF'
listeners.tcp.default = 5672
management.tcp.port = 15672
loopback_users.guest = false
heartbeat = 60
EOF
# __DEPLOY_CONF_END__ rabbitmq_conf

kubectl create namespace "${NS}" --dry-run=client -o yaml | kubectl apply -f -

kubectl -n "${NS}" create configmap "${APP}-conf" \
  --from-file=10-defaults.conf=./configs/rabbitmq.conf \
  --dry-run=client -o yaml | kubectl apply -f -

kubectl -n "${NS}" create secret generic "${APP}-secret" \
  --from-literal=username="${MQ_USER}" \
  --from-literal=password="${MQ_PASS}" \
  --dry-run=client -o yaml | kubectl apply -f -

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
    - name: amqp
      port: 5672
      targetPort: 5672
    - name: mgmt
      port: 15672
      targetPort: 15672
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
      securityContext:
        fsGroup: 999
      containers:
        - name: rabbitmq
          image: {{image}}
          imagePullPolicy: IfNotPresent
          env:
            - name: RABBITMQ_DEFAULT_USER
              valueFrom:
                secretKeyRef:
                  name: {{app_name}}-secret
                  key: username
            - name: RABBITMQ_DEFAULT_PASS
              valueFrom:
                secretKeyRef:
                  name: {{app_name}}-secret
                  key: password
          ports:
            - name: amqp
              containerPort: 5672
            - name: mgmt
              containerPort: 15672
          readinessProbe:
            exec:
              command:
                - rabbitmq-diagnostics
                - -q
                - ping
            initialDelaySeconds: 20
            periodSeconds: 10
            timeoutSeconds: 10
          livenessProbe:
            tcpSocket:
              port: 5672
            initialDelaySeconds: 60
            periodSeconds: 20
          resources:
            requests:
              cpu: {{req_cpu}}
              memory: {{req_mem}}
            limits:
              memory: {{limit_mem}}
          volumeMounts:
            - name: data
              mountPath: /var/lib/rabbitmq
            - name: conf
              mountPath: /etc/rabbitmq/conf.d/10-defaults.conf
              subPath: 10-defaults.conf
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
    - name: amqp
      port: 5672
      targetPort: 5672
${NP_LINE}
    - name: mgmt
      port: 15672
      targetPort: 15672
YAML

kubectl apply -f manifest.yaml

echo "等待 StatefulSet ${APP} 就绪..."
if ! kubectl -n "${NS}" rollout status statefulset/"${APP}" --timeout=300s; then
  echo "就绪超时，最近事件与 Pod 状态："
  kubectl -n "${NS}" get pods -l app="${APP}" -o wide || true
  kubectl -n "${NS}" describe pod -l app="${APP}" 2>/dev/null | tail -40 || true
  exit 1
fi

NODE_IP=$(kubectl get nodes -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}' 2>/dev/null || true)
[ -n "${NODE_IP}" ] || NODE_IP="{{__ip}}"

if [ "${EXPOSE}" = "yes" ]; then
  AMQP_PORT=$(kubectl -n "${NS}" get svc "${APP}" -o jsonpath='{.spec.ports[?(@.name=="amqp")].nodePort}' 2>/dev/null || true)
  UI_PORT=$(kubectl -n "${NS}" get svc "${APP}" -o jsonpath='{.spec.ports[?(@.name=="mgmt")].nodePort}' 2>/dev/null || true)
  printf 'AMQP=%s:%s\nCONSOLE=http://%s:%s\n' "${NODE_IP}" "${AMQP_PORT}" "${NODE_IP}" "${UI_PORT}" > endpoint.txt
  echo "RabbitMQ 已就绪（NodePort）"
  echo "  AMQP  : ${NODE_IP}:${AMQP_PORT}"
  echo "  管理台: http://${NODE_IP}:${UI_PORT}"
  if [ -n "${NODE_PORT}" ]; then
    echo "AMQP 端口来源: 手动指定 ${NODE_PORT}；管理台由集群分配"
  else
    echo "端口来源: 均由集群自动分配"
  fi
  echo "地址已写入 ${APP_DIR}/endpoint.txt"
else
  echo "AMQP=${APP}.${NS}.svc.cluster.local:5672" > endpoint.txt
  echo "CONSOLE=http://${APP}.${NS}.svc.cluster.local:15672" >> endpoint.txt
  echo "RabbitMQ 已就绪（ClusterIP，仅集群内可达）"
  echo "  AMQP  : ${APP}.${NS}.svc.cluster.local:5672"
  echo "  管理台: http://${APP}.${NS}.svc.cluster.local:15672"
  echo "如需对外暴露，把 expose 改为 yes 重跑本模板即可（数据盘保留）"
fi

echo "管理员: ${MQ_USER}（密码见 Secret ${APP}-secret）"
echo "清单目录: ${APP_DIR}/manifest.yaml"
echo "配置文件: ${APP_DIR}/configs/rabbitmq.conf"
