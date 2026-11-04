#!/bin/bash
set -e

# K8s 版 MySQL：StatefulSet + 可选 NodePort/ClusterIP。清单落「假根/命名空间/应用名」。
# 访问入口两档，避免 NodePort 冲突：
#   expose=yes  → NodePort（node_port 留空则由集群自动分配 30000-32767）
#   expose=no   → 仅 ClusterIP，只在集群内可达

# ==== 参数 ====
ROOT_DIR="{{root_dir}}"
NS="{{namespace}}"
APP="{{app_name}}"
IMAGE="{{image}}"
ROOT_PASS="{{root_password}}"
BUFFER_POOL="{{buffer_pool}}"
STORAGE="{{storage}}"
EXPOSE="{{expose}}"
NODE_PORT="{{node_port}}"
REQ_CPU="{{req_cpu}}"
REQ_MEM="{{req_mem}}"
LIMIT_MEM="{{limit_mem}}"

command -v kubectl &>/dev/null || { echo "未检测到 kubectl，请先执行「K8s · 安装客户端」模板"; exit 1; }
kubectl cluster-info &>/dev/null || { echo "kubectl 无法连接集群，请检查 kubeconfig"; exit 1; }
[ -n "${ROOT_PASS}" ] || { echo "root 密码不能为空"; exit 1; }
case "${ROOT_PASS}" in *$'\n'*) echo "密码不能包含换行符"; exit 1 ;; esac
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
# 挂在 /etc/mysql/conf.d/ 下与镜像自带 my.cnf 叠加，而不是整体覆盖。
if [ -f configs/my.cnf ]; then
  cp configs/my.cnf "configs/my.cnf.bak.$(date +%s)"
  echo "已备份原有 my.cnf"
fi
# __DEPLOY_CONF__ my_cnf
cat > configs/my.cnf <<MYCNF
[client]
default-character-set=utf8mb4
[mysql]
default-character-set=utf8mb4
[mysqld]
default_authentication_plugin=mysql_native_password
default-time_zone='+8:00'
skip-name-resolve
sql_mode=STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION
skip-log-bin
lower_case_table_names=1
max_connections=1000
innodb_buffer_pool_size=${BUFFER_POOL}
MYCNF
# __DEPLOY_CONF_END__ my_cnf

kubectl create namespace "${NS}" --dry-run=client -o yaml | kubectl apply -f -

kubectl -n "${NS}" create configmap "${APP}-cnf" \
  --from-file=custom.cnf=./configs/my.cnf \
  --dry-run=client -o yaml | kubectl apply -f -

kubectl -n "${NS}" create secret generic "${APP}-secret" \
  --from-literal=root-password="${ROOT_PASS}" \
  --dry-run=client -o yaml | kubectl apply -f -

# ==== 工作负载清单（固定部分）====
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
    - name: mysql
      port: 3306
      targetPort: 3306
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
        - name: mysql
          image: {{image}}
          imagePullPolicy: IfNotPresent
          env:
            - name: MYSQL_ROOT_PASSWORD
              valueFrom:
                secretKeyRef:
                  name: {{app_name}}-secret
                  key: root-password
            # root 允许从集群内任意 Pod 连接（仅初始化数据目录时生效）
            - name: MYSQL_ROOT_HOST
              value: "%"
          ports:
            - name: mysql
              containerPort: 3306
          readinessProbe:
            exec:
              command:
                - sh
                - -c
                - mysqladmin ping -h 127.0.0.1 -uroot -p"$MYSQL_ROOT_PASSWORD" --silent
            initialDelaySeconds: 15
            periodSeconds: 10
            timeoutSeconds: 5
          livenessProbe:
            tcpSocket:
              port: 3306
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
              mountPath: /var/lib/mysql
            - name: cnf
              mountPath: /etc/mysql/conf.d/custom.cnf
              subPath: custom.cnf
      volumes:
        - name: cnf
          configMap:
            name: {{app_name}}-cnf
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
    - name: mysql
      port: 3306
      targetPort: 3306
${NP_LINE}
YAML

kubectl apply -f manifest.yaml

echo "等待 StatefulSet ${APP} 就绪（首次初始化数据目录可能需要 1-2 分钟）..."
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
  echo "MySQL 已就绪（NodePort）: ${NODE_IP}:${ACTUAL_PORT}"
  if [ -n "${NODE_PORT}" ]; then
    echo "端口来源: 手动指定 ${NODE_PORT}"
  else
    echo "端口来源: 集群自动分配（实际端口见上行地址）"
  fi
  echo "地址已写入 ${APP_DIR}/endpoint.txt"
else
  DNS="${APP}.${NS}.svc.cluster.local:3306"
  echo "${DNS}" > endpoint.txt
  echo "MySQL 已就绪（ClusterIP，仅集群内可达）: ${DNS}"
  echo "如需对外暴露，把 expose 改为 yes 重跑本模板即可（数据盘保留）"
fi

echo "root 账号: root（密码见 Secret ${APP}-secret；MYSQL_ROOT_HOST=% 仅在首次初始化时生效）"
echo "清单目录: ${APP_DIR}/manifest.yaml"
echo "配置文件: ${APP_DIR}/configs/my.cnf"
