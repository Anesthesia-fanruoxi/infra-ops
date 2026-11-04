#!/bin/bash
set -e

# K8s 版 MinIO：StatefulSet + 可选 NodePort/ClusterIP。
# 双端口：9000（S3 API）与 9001（控制台）。node_port 只作用于 API，控制台端口始终由集群分配，
# 两个实际端口都会写进 endpoint.txt。

# ==== 参数 ====
ROOT_DIR="{{root_dir}}"
NS="{{namespace}}"
APP="{{app_name}}"
IMAGE="{{image}}"
ROOT_USER="{{root_user}}"
ROOT_PASS="{{root_password}}"
STORAGE="{{storage}}"
EXPOSE="{{expose}}"
NODE_PORT="{{node_port}}"
REQ_CPU="{{req_cpu}}"
REQ_MEM="{{req_mem}}"
LIMIT_MEM="{{limit_mem}}"

command -v kubectl &>/dev/null || { echo "未检测到 kubectl，请先执行「K8s · 安装客户端」模板"; exit 1; }
kubectl cluster-info &>/dev/null || { echo "kubectl 无法连接集群，请检查 kubeconfig"; exit 1; }
[ -n "${ROOT_USER}" ] || { echo "访问账号不能为空"; exit 1; }
[ -n "${ROOT_PASS}" ] || { echo "访问密码不能为空"; exit 1; }
[ "${#ROOT_USER}" -ge 3 ] || { echo "MinIO 账号至少 3 个字符"; exit 1; }
[ "${#ROOT_PASS}" -ge 8 ] || { echo "MinIO 密码至少 8 个字符"; exit 1; }
case "${ROOT_PASS}" in *$'\n'*) echo "密码不能包含换行符"; exit 1 ;; esac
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
  --from-literal=root-user="${ROOT_USER}" \
  --from-literal=root-password="${ROOT_PASS}" \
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
    - name: api
      port: 9000
      targetPort: 9000
    - name: console
      port: 9001
      targetPort: 9001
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
        - name: minio
          image: {{image}}
          imagePullPolicy: IfNotPresent
          command:
            - minio
            - server
            - /data
            - --console-address
            - :9001
          env:
            - name: MINIO_ROOT_USER
              valueFrom:
                secretKeyRef:
                  name: {{app_name}}-secret
                  key: root-user
            - name: MINIO_ROOT_PASSWORD
              valueFrom:
                secretKeyRef:
                  name: {{app_name}}-secret
                  key: root-password
          ports:
            - name: api
              containerPort: 9000
            - name: console
              containerPort: 9001
          readinessProbe:
            httpGet:
              path: /minio/health/live
              port: 9000
            initialDelaySeconds: 10
            periodSeconds: 10
          livenessProbe:
            httpGet:
              path: /minio/health/live
              port: 9000
            initialDelaySeconds: 30
            periodSeconds: 20
          resources:
            requests:
              cpu: {{req_cpu}}
              memory: {{req_mem}}
            limits:
              memory: {{limit_mem}}
          volumeMounts:
            - name: data
              mountPath: /data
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

# 控制台端口不指定 nodePort，始终由集群分配（避免用户还要为两个端口各算一个）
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
    - name: api
      port: 9000
      targetPort: 9000
${NP_LINE}
    - name: console
      port: 9001
      targetPort: 9001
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
  API_PORT=$(kubectl -n "${NS}" get svc "${APP}" -o jsonpath='{.spec.ports[?(@.name=="api")].nodePort}' 2>/dev/null || true)
  UI_PORT=$(kubectl -n "${NS}" get svc "${APP}" -o jsonpath='{.spec.ports[?(@.name=="console")].nodePort}' 2>/dev/null || true)
  printf 'API=%s:%s\nCONSOLE=http://%s:%s\n' "${NODE_IP}" "${API_PORT}" "${NODE_IP}" "${UI_PORT}" > endpoint.txt
  echo "MinIO 已就绪（NodePort）"
  echo "  S3 API : ${NODE_IP}:${API_PORT}"
  echo "  控制台 : http://${NODE_IP}:${UI_PORT}"
  if [ -n "${NODE_PORT}" ]; then
    echo "API 端口来源: 手动指定 ${NODE_PORT}；控制台由集群分配"
  else
    echo "端口来源: 均由集群自动分配"
  fi
  echo "地址已写入 ${APP_DIR}/endpoint.txt"
else
  echo "API=${APP}.${NS}.svc.cluster.local:9000" > endpoint.txt
  echo "CONSOLE=http://${APP}.${NS}.svc.cluster.local:9001" >> endpoint.txt
  echo "MinIO 已就绪（ClusterIP，仅集群内可达）"
  echo "  S3 API : ${APP}.${NS}.svc.cluster.local:9000"
  echo "  控制台 : http://${APP}.${NS}.svc.cluster.local:9001"
  echo "如需对外暴露，把 expose 改为 yes 重跑本模板即可（数据盘保留）"
fi

echo "账号: ${ROOT_USER}（密码见 Secret ${APP}-secret）"
echo "清单目录: ${APP_DIR}/manifest.yaml"
