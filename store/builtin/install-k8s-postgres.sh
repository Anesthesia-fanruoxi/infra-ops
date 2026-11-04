#!/bin/bash
set -e

# K8s 版 PostgreSQL：StatefulSet + 可选 NodePort/ClusterIP。
# PGDATA 指向数据盘子目录，避免挂载点里的 lost+found 让 initdb 报「directory not empty」。

# ==== 参数 ====
ROOT_DIR="{{root_dir}}"
NS="{{namespace}}"
APP="{{app_name}}"
IMAGE="{{image}}"
PG_USER="{{postgres_user}}"
PG_PASS="{{postgres_password}}"
PG_DB="{{postgres_db}}"
MAX_CONN="{{max_conn}}"
SHARED_BUF="{{shared_buffers}}"
STORAGE="{{storage}}"
EXPOSE="{{expose}}"
NODE_PORT="{{node_port}}"
REQ_CPU="{{req_cpu}}"
REQ_MEM="{{req_mem}}"
LIMIT_MEM="{{limit_mem}}"

command -v kubectl &>/dev/null || { echo "未检测到 kubectl，请先执行「K8s · 安装客户端」模板"; exit 1; }
kubectl cluster-info &>/dev/null || { echo "kubectl 无法连接集群，请检查 kubeconfig"; exit 1; }
[ -n "${PG_PASS}" ] || { echo "数据库密码不能为空"; exit 1; }
case "${PG_PASS}" in *$'\n'*) echo "密码不能包含换行符"; exit 1 ;; esac
case "${EXPOSE}" in
  yes|no) ;;
  "") EXPOSE="yes" ;;
  *) echo "expose 只能是 yes 或 no，当前值: ${EXPOSE}"; exit 1 ;;
esac

APP_DIR="${ROOT_DIR}/${NS}/${APP}"
mkdir -p "${APP_DIR}"
cd "${APP_DIR}"
echo "工作目录: ${APP_DIR}"

kubectl create namespace "${NS}" --dry-run=client -o yaml | kubectl apply -f -

kubectl -n "${NS}" create secret generic "${APP}-secret" \
  --from-literal=postgres-password="${PG_PASS}" \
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
    - name: postgres
      port: 5432
      targetPort: 5432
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
        - name: postgres
          image: {{image}}
          imagePullPolicy: IfNotPresent
          args:
            - -c
            - max_connections={{max_conn}}
            - -c
            - shared_buffers={{shared_buffers}}
          env:
            - name: POSTGRES_USER
              value: {{postgres_user}}
            - name: POSTGRES_DB
              value: {{postgres_db}}
            - name: POSTGRES_PASSWORD
              valueFrom:
                secretKeyRef:
                  name: {{app_name}}-secret
                  key: postgres-password
            # 数据盘子目录：挂载点根目录常有 lost+found，initdb 要求目标目录为空
            - name: PGDATA
              value: /var/lib/postgresql/data/pgdata
          ports:
            - name: postgres
              containerPort: 5432
          readinessProbe:
            exec:
              command:
                - sh
                - -c
                - pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB"
            initialDelaySeconds: 10
            periodSeconds: 10
          livenessProbe:
            tcpSocket:
              port: 5432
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
              mountPath: /var/lib/postgresql/data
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
    - name: postgres
      port: 5432
      targetPort: 5432
${NP_LINE}
YAML

kubectl apply -f manifest.yaml

echo "等待 StatefulSet ${APP} 就绪（首次初始化数据目录可能需要 1 分钟）..."
if ! kubectl -n "${NS}" rollout status statefulset/"${APP}" --timeout=300s; then
  echo "就绪超时，最近事件与 Pod 状态："
  kubectl -n "${NS}" get pods -l app="${APP}" -o wide || true
  kubectl -n "${NS}" describe pod -l app="${APP}" 2>/dev/null | tail -40 || true
  exit 1
fi

NODE_IP=$(kubectl get nodes -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}' 2>/dev/null || true)
[ -n "${NODE_IP}" ] || NODE_IP="{{__ip}}"

if [ "${EXPOSE}" = "yes" ]; then
  ACTUAL_PORT=$(kubectl -n "${NS}" get svc "${APP}" -o jsonpath='{.spec.ports[0].nodePort}' 2>/dev/null || true)
  echo "${NODE_IP}:${ACTUAL_PORT}" > endpoint.txt
  echo "PostgreSQL 已就绪（NodePort）: ${NODE_IP}:${ACTUAL_PORT}"
  if [ -n "${NODE_PORT}" ]; then
    echo "端口来源: 手动指定 ${NODE_PORT}"
  else
    echo "端口来源: 集群自动分配（实际端口见上行地址）"
  fi
  echo "地址已写入 ${APP_DIR}/endpoint.txt"
else
  DNS="${APP}.${NS}.svc.cluster.local:5432"
  echo "${DNS}" > endpoint.txt
  echo "PostgreSQL 已就绪（ClusterIP，仅集群内可达）: ${DNS}"
  echo "如需对外暴露，把 expose 改为 yes 重跑本模板即可（数据盘保留）"
fi

echo "账号: ${PG_USER} / 数据库: ${PG_DB}（密码见 Secret ${APP}-secret）"
echo "清单目录: ${APP_DIR}/manifest.yaml"
