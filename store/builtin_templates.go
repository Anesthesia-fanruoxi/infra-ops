// 内置部署模板元数据与加载。
// 脚本统一存于 builtin/*.sh（经 go:embed 嵌入），避免在 Go 字符串字面量中维护 shell，
// 彻底规避转义/缩进污染；非 shell 资源（如 nginx.conf）经占位符 @@KEY@@ 注入脚本。
package store

import (
	"database/sql"
	"embed"
	"errors"
	"strings"
)

//go:embed builtin stacks/elasticsearch stacks/rocketmq stacks/rabbitmq
var builtinFS embed.FS

type builtinTemplate struct {
	name        string
	description string
	category    string            // 功能分类：系统/运行时/容器/镜像仓库/Web·网关/数据库/缓存/消息队列/配置注册中心/搜索引擎/可观测·监控
	target      string            // 执行目标：空=host（Docker/二进制） | "k8s"=在控制面节点生成 manifest.yaml 并 kubectl apply
	variables   string            // JSON: [{name,label,default,required}]
	tags        string            // JSON: ["关系型","时序"...] 类型标签（卡片小徽标，数据库/存储类细分）
	services    string            // JSON: [{name,url,web}]
	requires    string            // JSON: [{check,hint}] 前置依赖检查
	configs     string            // JSON: [{key,label,file,hint,required}] 可被用户覆盖的配置文件
	needAssets  string            // JSON: [{key,version,file_name,remote_dir,desc,fetch_urls}] 离线资产（平台优先分发，脚本兜底下载）
	path        string            // builtinFS 内相对脚本路径
	assets      map[string]string // 资源路径 -> 注入脚本占位符 @@KEY@@ 的内容
}

// requiresDocker 常见前置依赖：目标主机须已装 Docker，且 daemon 可用。
// 分两条检查是为了让提示能落到具体环节：装了但服务没起来，和根本没装，处理方式完全不同。
const requiresDocker = `[{"check":"command -v docker >/dev/null 2>&1","hint":"此模板基于 Docker，请先在主机执行「安装 Docker」模板"},{"check":"docker info >/dev/null 2>&1","hint":"Docker 已安装但 daemon 不可用：请在目标机执行 systemctl enable --now docker，并确认数据目录（默认 /data/docker）空间与权限正常"}]`

var builtinTemplates = []builtinTemplate{
	{
		name:        "新增 Linux 用户",
		description: "创建带家目录和 bash 的普通用户，已存在则跳过。",
		category:    "系统",
		variables:   `[{"name":"username","label":"用户名","default":"","required":true}]`,
		path:        "builtin/add-linux-user.sh",
	},
	{
		name:        "修改主机名",
		description: "为当前主机设置新主机名：在第三步「自定义变量」中为每台主机分别填写各自的新名字（留空会校验失败）。持久化 hostname、更新 /etc/hosts，并自动同步平台台账中的主机名。",
		category:    "系统",
		variables:   `[{"name":"new_name","label":"新主机名","default":"","required":true}]`,
		path:        "builtin/set-hostname.sh",
	},
	{
		name:        "安装 Docker",
		description: "适配 Rocky/CentOS 9/10：阿里云源安装最新版 Docker CE（含 buildx/compose 插件），写入 daemon.json（镜像加速/日志轮转/数据目录）。已安装则跳过。",
		category:    "工具",
		variables:   `[]`,
		path:        "builtin/install-docker.sh",
	},
	{
		name:        "安装 OpenResty",
		description: "OpenResty 官方源安装最新版（Rocky/EL 8/9；Rocky 10 自动回退 el9 源），并落盘生产级 nginx.conf 主配置（含 cert / conf.d 等目录自动创建、语法校验与 reload）。已安装则跳过安装、仅重写配置。",
		category:    "工具",
		variables:   `[]`,
		services:    `[{"name":"OpenResty","url":"http://{{ip}}","web":true}]`,
		configs:     `[{"key":"nginx_conf","label":"主配置文件 nginx.conf","file":"/usr/local/openresty/nginx/conf/nginx.conf","hint":"默认使用平台生产级 nginx.conf；粘贴完整自定义 nginx.conf 将整体覆盖，写入后仍会做语法校验并 reload","required":false}]`,
		path:        "builtin/install-openresty.sh",
		assets:      map[string]string{"NGINX_CONF": "builtin/openresty-nginx.conf"},
	},
	{
		name:        "安装 OpenJDK",
		description: "二进制包安装指定版本 OpenJDK（华为云镜像源，x64/aarch64 自适应），写入 /etc/profile.d/java.sh 环境变量，同版本已装则跳过。",
		category:    "工具",
		variables:   `[{"name":"version","label":"JDK 大版本","default":"17","required":true},{"name":"install_dir","label":"安装目录","default":"/usr/local","required":true}]`,
		path:        "builtin/install-jdk.sh",
	},
	{
		name:        "部署 MySQL",
		description: "docker compose 部署 MySQL 单机（生成 compose.yml 落盘，改参数后 up -d 平滑生效）：utf8mb4/生产参数 my.cnf（已有则备份）、middleware_net 共享网络、数据目录持久化、等待就绪。root 密码仅首次初始化数据时生效。依赖 Docker。",
		category:    "数据库",
		requires:    requiresDocker,
		variables:   `[{"name":"root_password","label":"root 密码","default":"","required":true},{"name":"port","label":"端口","default":"3306","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/mysql","required":true},{"name":"image","label":"镜像","default":"mysql:8.0","required":true}]`,
		path:        "builtin/install-mysql.sh",
		tags:        `["关系型"]`,
		services:    `[{"name":"MySQL","url":"mysql://{{ip}}:{{port}}","web":false}]`,
		configs:     `[{"key":"my_cnf","label":"主配置文件 my.cnf","file":"{{home_dir}}/my.cnf","hint":"默认使用生产参数 my.cnf；粘贴完整自定义 my.cnf（含 [client]/[mysql]/[mysqld] 段）将整体覆盖","required":false}]`,
	},
	{
		name:        "部署 Redis",
		description: "docker compose 部署 Redis（生成 compose.yml 落盘）：密码认证、AOF 持久化、middleware_net 共享网络、数据目录持久化、健康检查。依赖 Docker。",
		category:    "数据库",
		requires:    requiresDocker,
		variables:   `[{"name":"password","label":"访问密码","default":"","required":true},{"name":"port","label":"端口","default":"6379","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/redis","required":true},{"name":"image","label":"镜像","default":"redis:7","required":true}]`,
		path:        "builtin/install-redis.sh",
		tags:        `["缓存"]`,
		services:    `[{"name":"Redis","url":"redis://{{ip}}:{{port}}","web":false}]`,
	},
	{
		name:        "部署 MongoDB",
		description: "docker compose 部署 MongoDB（生成 compose.yml 落盘）：自定义 mongod.conf（已有则备份）、middleware_net 共享网络、数据目录持久化，首次自动创建管理员用户（已存在则跳过）。依赖 Docker。",
		category:    "数据库",
		requires:    requiresDocker,
		variables:   `[{"name":"admin_username","label":"管理员用户名","default":"admin","required":true},{"name":"admin_password","label":"管理员密码","default":"","required":true},{"name":"port","label":"端口","default":"27017","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/mongodb","required":true},{"name":"image","label":"镜像","default":"mongo:6.0","required":true}]`,
		path:        "builtin/install-mongo.sh",
		tags:        `["文档型"]`,
		services:    `[{"name":"MongoDB","url":"mongodb://{{ip}}:{{port}}","web":false}]`,
	},
	{
		name:        "部署 RabbitMQ",
		description: "docker compose 部署 RabbitMQ（management 版，生成 compose.yml 落盘）：middleware_net 共享网络、可选延迟队列插件（优先使用平台本地资产并在部署前分发到目标机，本地缺失时才由目标机现场下载；GitHub 官方源多加速地址轮换重试，已存在则跳过）、插件启用状态校验。依赖 Docker。",
		category:    "消息队列",
		requires:    requiresDocker,
		variables:   `[{"name":"home_dir","label":"服务主目录","default":"/data/rabbitmq","required":true},{"name":"username","label":"管理员用户名","default":"root","required":true},{"name":"password","label":"管理员密码","default":"","required":true},{"name":"amqp_port","label":"AMQP 端口","default":"5672","required":true},{"name":"mgmt_port","label":"管理界面端口","default":"15672","required":true},{"name":"delayed_plugin","label":"安装延迟队列插件(yes/no)","default":"yes","required":true},{"name":"image","label":"镜像","default":"rabbitmq:3.11.15-management","required":true}]`,
		// 默认镜像 3.11.15 → 插件 3.11.1（与套件 assets.go 的版本矩阵同源）。
		// 资产 key 与套件一致，因此套件里上传过的 .ez 在基础模板里可直接复用。
		needAssets: `[{"key":"rabbitmq_delayed_message_exchange","version":"3.11.1","file_name":"rabbitmq_delayed_message_exchange-3.11.1.ez","remote_dir":"{{home_dir}}/plugins","desc":"RabbitMQ 延迟队列插件（优先用平台本地文件分发，缺失时目标机现场下载）","fetch_urls":["https://gh-proxy.com/https://github.com/rabbitmq/rabbitmq-delayed-message-exchange/releases/download/3.11.1/rabbitmq_delayed_message_exchange-3.11.1.ez","https://gh.ddlc.top/https://github.com/rabbitmq/rabbitmq-delayed-message-exchange/releases/download/3.11.1/rabbitmq_delayed_message_exchange-3.11.1.ez","https://ghfast.top/https://github.com/rabbitmq/rabbitmq-delayed-message-exchange/releases/download/3.11.1/rabbitmq_delayed_message_exchange-3.11.1.ez","https://github.com/rabbitmq/rabbitmq-delayed-message-exchange/releases/download/3.11.1/rabbitmq_delayed_message_exchange-3.11.1.ez"]}]`,
		path:       "builtin/install-rabbitmq.sh",
		services:   `[{"name":"RabbitMQ 管理","url":"http://{{ip}}:{{mgmt_port}}","web":true}]`,
	},
	{
		name:        "部署 Nacos",
		description: "docker compose 部署 Nacos 单机版（MySQL 存储，生成 compose.yml 落盘）：必须指定一个已有的 MySQL（本模板不会创建 MySQL 实例），只需提供连接地址；平台会用该连接的管理员账号自动建库、建应用账号并初始化 nacos 表结构（已初始化则跳过），再由业务账号启动服务，控制台就绪检查。",
		category:    "配置注册中心",
		requires:    requiresDocker,
		variables:   `[{"name":"db_conn","label":"MySQL 连接（选平台连接，留空则手动填写地址）","default":"","required":false,"type":"mysql"},{"name":"db_host","label":"MySQL 地址（host[:port]）","default":"","required":true},{"name":"db_port","label":"MySQL 端口（自动带出，默认 3306）","default":"3306","required":true,"type":"hidden"},{"name":"db_admin_user","label":"MySQL 管理员账号（自动建库/建账号用）","default":"root","required":true},{"name":"db_admin_password","label":"MySQL 管理员密码（复用平台连接时自动带出）","default":"","required":false},{"name":"db_username","label":"Nacos 数据库账号","default":"nacos","required":true},{"name":"db_password","label":"Nacos 数据库密码（留空自动生成）","default":"","required":false},{"name":"port","label":"控制台端口","default":"8848","required":true},{"name":"grpc_port","label":"gRPC 端口","default":"9848","required":true},{"name":"image","label":"镜像","default":"nacos/nacos-server:v2.1.0","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/nacos","required":true},{"name":"client_image","label":"MySQL 客户端镜像","default":"mysql:8.0","required":false,"type":"hidden"}]`,
		path:        "builtin/install-nacos.sh",
		services:    `[{"name":"Nacos 控制台","url":"http://{{ip}}:{{port}}/nacos/","web":true}]`,
		assets:      map[string]string{"NACOS_SQL": "builtin/nacos-init.sql"},
	},
	{
		name:        "部署 Elasticsearch",
		description: "docker compose 部署 Elasticsearch 单机（生成 compose.yml 落盘，开启安全认证、关闭 HTTPS）：数据目录自动授权 uid=1000、Docker 原生健康检查、JVM 内存可调。elastic 密码可自定义（≥6 位、不含单引号）；留空则由平台随机生成。密码写入服务目录 secrets.env，重跑沿用同一把；已有数据且密码不一致时经 ES API 自动改密对齐，部署日志会打印当前密码。依赖 Docker。",
		category:    "数据库",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"端口","default":"9200","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/elasticsearch","required":true},{"name":"java_opts","label":"JVM 内存","default":"-Xms512m -Xmx512m","required":true},{"name":"image","label":"镜像","default":"docker.elastic.co/elasticsearch/elasticsearch:8.11.0","required":true},{"name":"elastic_password","label":"elastic 密码（留空自动生成）","default":"","required":false,"type":"password"}]`,
		path:        "builtin/install-elasticsearch.sh",
		tags:        `["搜索","分析"]`,
		services:    `[{"name":"Elasticsearch","url":"http://{{ip}}:{{port}}","web":true}]`,
	},
	{
		name:        "部署 Kibana",
		description: "docker compose 部署 Kibana（生成 compose.yml 落盘）：自动通过 ES API 设置 kibana_system 密码（幂等覆盖）、middleware_net 网络容器名互连、状态接口就绪检查。须先在同一主机执行「部署 Elasticsearch」。",
		category:    "可视化",
		requires:    requiresDocker,
		variables:   `[{"name":"elastic_password","label":"elastic 密码（见「部署 Elasticsearch」的部署日志）","default":"","required":true},{"name":"kibana_password","label":"kibana_system 密码","default":"","required":true},{"name":"port","label":"端口","default":"5601","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/kibana","required":true},{"name":"image","label":"镜像","default":"docker.elastic.co/kibana/kibana:8.11.0","required":true}]`,
		path:        "builtin/install-kibana.sh",
		services:    `[{"name":"Kibana","url":"http://{{ip}}:{{port}}","web":true}]`,
	},
	{
		name:        "安装 Docker Registry",
		description: "docker compose 方式基于官方 registry:2 镜像部署私有镜像仓库（生成 compose.yml 落盘）：数据目录持久化（重建容器不丢数据）、可选 htpasswd 基础认证、开机自启与 /v2/ 健康检查，输出推送示例与客户端 insecure-registries 配置提示。依赖 Docker。",
		category:    "工具",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"监听端口","default":"5000","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/registry","required":true},{"name":"username","label":"认证用户名（留空免认证）","default":"","required":false},{"name":"password","label":"认证密码（启用认证时必填）","default":"","required":false}]`,
		services:    `[{"name":"Docker Registry","url":"http://{{ip}}:{{port}}","web":true}]`,
		path:        "builtin/install-registry.sh",
	},
	{
		name:        "部署 VictoriaMetrics",
		description: "以 docker compose 方式部署单机版 VictoriaMetrics 时序数据库（v1.150.0）：数据目录持久化、保留周期可调、healthcheck 自检并接入 middleware_net 共享网络。生成 compose.yml 落盘，后续改参数直接编辑后 compose up 即可平滑应用。输出 vmui 地址与 Prometheus remote_write 接入点。依赖 Docker。",
		category:    "数据库",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"监听端口","default":"8428","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/victoriametrics","required":true},{"name":"retention","label":"数据保留（月）","default":"3","required":true},{"name":"image","label":"镜像","default":"victoriametrics/victoria-metrics:v1.150.0","required":true}]`,
		services:    `[{"name":"VictoriaMetrics vmui","url":"http://{{ip}}:{{port}}/vmui","web":true}]`,
		path:        "builtin/install-victoriametrics.sh",
		tags:        `["时序"]`,
	},
	{
		name:        "部署 VictoriaLogs（vmlog）",
		description: "docker compose 部署单机版 VictoriaLogs 日志库（俗称 vmlog，v1.53.0）：数据目录持久化、保留天数可调、可选经 vmauth 开启 Basic Auth 鉴权（开启后 VictoriaLogs 不对外暴露，仅 vmauth 监听端口并反代）。生成 compose.yml 落盘，改参数后 compose up 即可平滑应用。依赖 Docker。",
		category:    "监控",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"监听端口","default":"9428","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/victorialogs","required":true},{"name":"retention_days","label":"数据保留（天）","default":"30","required":true},{"name":"enable_auth","label":"开启鉴权（经 vmauth）","default":"false","required":true,"type":"bool"},{"name":"auth_username","label":"鉴权用户名","default":"admin","required":true,"show_if":{"field":"enable_auth","in":["true","yes"]}},{"name":"auth_password","label":"鉴权密码（留空随机生成）","default":"","required":false,"type":"password","show_if":{"field":"enable_auth","in":["true","yes"]}},{"name":"vmauth_image","label":"vmauth 镜像","default":"victoriametrics/vmauth:v1.150.0","required":true,"show_if":{"field":"enable_auth","in":["true","yes"]}},{"name":"image","label":"VictoriaLogs 镜像","default":"victoriametrics/victoria-logs:v1.53.0","required":true}]`,
		services:    `[{"name":"VictoriaLogs vmui","url":"http://{{ip}}:{{port}}/select/vmui","web":true}]`,
		path:        "builtin/install-victorialogs.sh",
		tags:        `["日志","监控"]`,
	},
	{
		name:        "部署 Prometheus",
		description: "docker compose 部署 Prometheus 时序监控（生成 compose.yml 落盘）：TSDB 数据持久化、保留天数可调、/targets 状态自检并接入 middleware_net 共享网络。抓取目标走 file_sd（conf/targets/ 下编辑 10s 自动生效，适合对接自研采集器）；可选 remote_write 直推 VictoriaMetrics。生成 compose.yml 落盘，改参数编辑后 compose up 即可平滑应用。依赖 Docker。",
		category:    "监控",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"监听端口","default":"9090","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/prometheus","required":true},{"name":"retention_days","label":"数据保留（天）","default":"30","required":true},{"name":"remote_write_url","label":"remote_write 地址（如 VictoriaMetrics，可留空）","default":"","required":false},{"name":"image","label":"镜像","default":"prom/prometheus:v2.55.1","required":true}]`,
		services:    `[{"name":"Prometheus","url":"http://{{ip}}:{{port}}","web":true}]`,
		path:        "builtin/install-prometheus.sh",
		tags:        `["时序","监控"]`,
	},
	{
		name:        "内核网络参数调优",
		description: "开启 BBR 拥塞控制并批量应用生产级内核/网络参数：覆盖 TCP 连接生命周期、连接队列与收发缓冲、TCP 特性、文件句柄/inotify/内存，配置与每项作用注释写入 /etc/sysctl.d/99-tuning.conf，逐条容错应用。",
		category:    "系统",
		variables:   `[]`,
		path:        "builtin/kernel-tuning.sh",
	},
	{
		name:        "K8s 节点初始化",
		description: "Kubernetes 节点统一前置初始化，供后续用 sealos 等工具部署 K8s 集群前，把节点预置到可用状态。各动作按变量开关控制（默认全开，可据需排除已处理项）：关闭 swap（kubelet 硬性要求）、关闭 SELinux 与 firewalld、加载 overlay/br_netfilter 并启用 ip_forward 与桥接转发、eBPF（Cilium）内核调优（关 rp_filter、启 bpf_jit、挂载 bpffs）、chrony 时间同步、预装 containerd（systemd cgroup 驱动）。幂等可重复执行，不修改既有业务配置。",
		category:    "系统",
		variables:   `[{"name":"swap_off","label":"关闭 swap","default":"yes","required":true},{"name":"selinux_off","label":"关闭 SELinux","default":"yes","required":true},{"name":"firewall_off","label":"关闭 firewalld","default":"yes","required":true},{"name":"net_forward","label":"内核模块与网络转发","default":"yes","required":true},{"name":"ebpf_tune","label":"eBPF/Cilium 内核调优","default":"yes","required":true},{"name":"time_sync","label":"chrony 时间同步","default":"yes","required":true},{"name":"install_containerd","label":"预装 containerd","default":"yes","required":true}]`,
		path:        "builtin/k8s-init.sh",
	},
	{
		name:        "部署 RocketMQ",
		description: "docker compose 部署 RocketMQ（namesrv + broker 双容器，生成 compose.yml 落盘）：broker.conf 自动指向主机 IP（brokerIP1）、middleware_net 共享网络、store 持久化、自动创建主题。内存受限主机建议仅单 broker。依赖 Docker。",
		category:    "消息队列",
		requires:    requiresDocker,
		variables:   `[{"name":"ns_port","label":"namesrv 端口","default":"9876","required":true},{"name":"broker_port","label":"broker 端口","default":"10911","required":true},{"name":"vip_port","label":"VIP 端口(10909)","default":"10909","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/rocketmq","required":true},{"name":"image","label":"镜像","default":"apache/rocketmq:4.9.7","required":true}]`,
		path:        "builtin/install-rocketmq.sh",
	},
	{
		name:        "部署 Kafka",
		description: "docker compose 部署 Kafka（bitnami KRaft 单节点，无需 Zookeeper，生成 compose.yml 落盘）：自动创建主题、middleware_net 共享网络、数据持久化。生产者/消费者用 {{__ip}}:{{port}} 接入。依赖 Docker。",
		category:    "消息队列",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"端口","default":"9092","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/kafka","required":true},{"name":"image","label":"镜像","default":"bitnami/kafka:3.6","required":true}]`,
		path:        "builtin/install-kafka.sh",
	},
	{
		name:        "部署 Consul",
		description: "docker compose 部署 Consul 单 agent（server + ui，生成 compose.yml 落盘）：middleware_net 共享网络、数据持久化。服务注册/发现用 http://{{__ip}}:{{port}}。依赖 Docker。",
		category:    "配置注册中心",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"HTTP 端口","default":"8500","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/consul","required":true},{"name":"image","label":"镜像","default":"hashicorp/consul:1.18","required":true}]`,
		services:    `[{"name":"Consul UI","url":"http://{{ip}}:{{port}}/ui","web":true}]`,
		path:        "builtin/install-consul.sh",
	},
	{
		name:        "部署 etcd",
		description: "docker compose 部署 etcd 单节点（生成 compose.yml 落盘）：middleware_net 共享网络、数据持久化。客户端 API v3 端口 2379，Peer 端口 2380。依赖 Docker。",
		category:    "配置注册中心",
		requires:    requiresDocker,
		variables:   `[{"name":"client_port","label":"客户端端口","default":"2379","required":true},{"name":"peer_port","label":"Peer 端口","default":"2380","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/etcd","required":true},{"name":"image","label":"镜像","default":"quay.io/coreos/etcd:v3.5.10","required":true}]`,
		path:        "builtin/install-etcd.sh",
	},
	{
		name:        "部署 Zookeeper",
		description: "docker compose 部署 Zookeeper 单节点（生成 compose.yml 落盘）：middleware_net 共享网络、data 与 datalog 分离持久化。客户端端口 2181。依赖 Docker。",
		category:    "配置注册中心",
		requires:    requiresDocker,
		variables:   `[{"name":"client_port","label":"客户端端口","default":"2181","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/zookeeper","required":true},{"name":"image","label":"镜像","default":"zookeeper:3.8","required":true}]`,
		services:    `[{"name":"Zookeeper","url":"zk://{{ip}}:{{client_port}}","web":false}]`,
		path:        "builtin/install-zookeeper.sh",
	},
	{
		name:        "部署 XXL-JOB 调度中心",
		description: "docker compose 部署 XXL-JOB 调度中心（生成 compose.yml 落盘）：复用平台已有 MySQL，自动建库建账号并导入官方表结构（幂等；首次初始化时把 admin 登录密码改为填写的值，重跑不会重置）；middleware_net 共享网络、日志目录持久化、端口就绪检查。执行器侧需配置一致的 accessToken。依赖 Docker。",
		category:    "任务调度",
		requires:    requiresDocker,
		variables:   `[{"name":"db_conn","label":"MySQL 连接（选平台连接，留空则手动填写地址）","default":"","required":false,"type":"mysql"},{"name":"db_host","label":"MySQL 地址（host[:port]）","default":"","required":true},{"name":"db_port","label":"MySQL 端口（自动带出，默认 3306）","default":"3306","required":true,"type":"hidden"},{"name":"db_admin_user","label":"MySQL 管理员账号（自动建库/建账号用）","default":"root","required":true},{"name":"db_admin_password","label":"MySQL 管理员密码（复用平台连接时自动带出）","default":"","required":false},{"name":"db_username","label":"数据库账号","default":"xxljob","required":true},{"name":"db_password","label":"数据库密码（留空自动生成）","default":"","required":false},{"name":"admin_password","label":"控制台 admin 登录密码","default":"","required":true},{"name":"access_token","label":"执行器通信 accessToken（可空）","default":"","required":false},{"name":"port","label":"控制台端口","default":"8080","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/xxl-job","required":true},{"name":"image","label":"镜像","default":"xuxueli/xxl-job-admin:latest","required":true},{"name":"client_image","label":"MySQL 客户端镜像","default":"mysql:8.0","required":false,"type":"hidden"}]`,
		path:        "builtin/install-xxljob.sh",
		assets:      map[string]string{"XXLJOB_SQL": "builtin/xxljob-schema.sql"},
		tags:        `["任务调度"]`,
		services:    `[{"name":"XXL-JOB 控制台","url":"http://{{ip}}:{{port}}/xxl-job-admin","web":true}]`,
	},
	{
		name:        "部署 Apollo 配置中心（Config + Admin + Portal）",
		description: "docker compose 一次部署 Apollo 的 ConfigService、AdminService 与 Portal 管理界面（生成一份 compose.yml 落盘，三个服务同网络互连，不需要手填 Config 地址）：复用平台已有 MySQL，自动建 ApolloConfigDB / ApolloPortalDB、建应用账号并导入官方表结构（幂等，已初始化则跳过）；Portal 的环境列表与 Meta 地址写入其 ServerConfig，重跑时跟随当前主机 IP 与 Config 端口自动刷新，不会残留旧地址；Config 内置 Eureka 供 Admin 注册；显式指定对外注册地址，规避容器内网 IP 注册问题；三个服务的日志目录分别持久化。Portal 默认账号 apollo / admin（首次登录请在「管理员工具」改密）；不需要管理界面时把「同时部署 Portal」设为 no，只装 Config + Admin。内置表结构取自官方 2.5.2，镜像版本请与之保持一致（升大版本需同步替换 SQL）。依赖 Docker。",
		category:    "配置注册中心",
		requires:    requiresDocker,
		variables:   `[{"name":"db_conn","label":"MySQL 连接（选平台连接，留空则手动填写地址）","default":"","required":false,"type":"mysql"},{"name":"db_host","label":"MySQL 地址（host[:port]）","default":"","required":true},{"name":"db_port","label":"MySQL 端口（自动带出，默认 3306）","default":"3306","required":true,"type":"hidden"},{"name":"db_admin_user","label":"MySQL 管理员账号（自动建库/建账号用）","default":"root","required":true},{"name":"db_admin_password","label":"MySQL 管理员密码（复用平台连接时自动带出）","default":"","required":false},{"name":"db_username","label":"数据库账号","default":"apollo","required":true},{"name":"db_password","label":"数据库密码（留空自动生成）","default":"","required":false},{"name":"config_port","label":"ConfigService 端口","default":"8080","required":true},{"name":"admin_port","label":"AdminService 端口","default":"8090","required":true},{"name":"deploy_portal","label":"同时部署 Portal 管理界面","default":"yes","required":true,"type":"select","options":[{"value":"yes","label":"是（Config + Admin + Portal）"},{"value":"no","label":"否（只装 Config + Admin）"}]},{"name":"portal_port","label":"Portal 端口","default":"8070","required":true,"show_if":{"field":"deploy_portal","in":["yes"]}},{"name":"image_config","label":"ConfigService 镜像","default":"apolloconfig/apollo-configservice:2.5.2","required":true},{"name":"image_admin","label":"AdminService 镜像","default":"apolloconfig/apollo-adminservice:2.5.2","required":true},{"name":"image_portal","label":"Portal 镜像","default":"apolloconfig/apollo-portal:2.5.2","required":true,"show_if":{"field":"deploy_portal","in":["yes"]}},{"name":"java_opts","label":"JVM 参数（Config/Admin/Portal 共用）","default":"-Xms1024m -Xmx1024m","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/apollo","required":true},{"name":"client_image","label":"MySQL 客户端镜像","default":"mysql:8.0","required":false,"type":"hidden"}]`,
		path:        "builtin/install-apollo.sh",
		assets:      map[string]string{"APOLLO_SQL": "builtin/apollo-configdb.sql", "APOLLO_PORTAL_SQL": "builtin/apollo-portaldb.sql"},
		tags:        `["配置中心"]`,
		services:    `[{"name":"Apollo ConfigService","url":"http://{{ip}}:{{config_port}}","web":true},{"name":"Apollo AdminService","url":"http://{{ip}}:{{admin_port}}","web":false},{"name":"Apollo Portal","url":"http://{{ip}}:{{portal_port}}","web":true}]`,
	},
	{
		name:        "部署 Eureka 注册中心",
		description: "docker compose 部署 Eureka Server 单机 standalone（使用镜像自带 dev profile：不向自己注册、不拉注册表，生成 compose.yml 落盘）：middleware_net 共享网络、注册接口就绪检查。镜像配置中 eureka.environment 引用了必填变量 ENVIRONMENT，脚本已固定注入 dev；缺失时上下文初始化会失败并被吞掉，进程看似启动成功但控制台首页与注册接口全部 500。镜像默认 latest，仓库无该标签时请在第三步改成具体版本号。依赖 Docker。",
		category:    "配置注册中心",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"服务端口","default":"8761","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/eureka","required":true},{"name":"image","label":"镜像","default":"steeltoeoss/eureka-server:latest","required":true}]`,
		path:        "builtin/install-eureka.sh",
		tags:        `["注册中心"]`,
		services:    `[{"name":"Eureka 控制台","url":"http://{{ip}}:{{port}}","web":true}]`,
	},
	{
		name:        "部署 Seata Server",
		description: "docker compose 部署 Seata 分布式事务 Server（生成 application.yml 与 compose.yml 落盘）：注册中心二选一——Eureka（部署前自动探活）或 Nacos（含命名空间 / 账号，Nacos 2.x 会额外探测 gRPC 端口）；存储默认 MySQL（自动建 seata 库建账号并导入官方表结构，幂等），也可切成 file 零依赖模式；控制台账号密码可改，事务端口与控制台端口就绪检查。依赖 Docker。",
		category:    "分布式事务",
		requires:    requiresDocker,
		variables:   `[{"name":"registry_type","label":"注册中心类型","default":"eureka","required":true,"type":"select","options":[{"value":"eureka","label":"Eureka"},{"value":"nacos","label":"Nacos"}]},{"name":"registry_ip","label":"对外注册 IP（留空则用目标机 IP，客户端靠它连上来）","default":"","required":false},{"name":"eureka_url","label":"Eureka 地址（如 http://ip:8761，可省略协议，自动补 /eureka）","default":"","required":true,"show_if":{"field":"registry_type","in":["eureka"]}},{"name":"nacos_addr","label":"Nacos 地址（如 ip:8848）","default":"","required":true,"show_if":{"field":"registry_type","in":["nacos"]}},{"name":"nacos_namespace","label":"Nacos 命名空间（可空，默认 public）","default":"","required":false,"show_if":{"field":"registry_type","in":["nacos"]}},{"name":"nacos_username","label":"Nacos 用户名","default":"nacos","required":false,"show_if":{"field":"registry_type","in":["nacos"]}},{"name":"nacos_password","label":"Nacos 密码","default":"nacos","required":false,"show_if":{"field":"registry_type","in":["nacos"]}},{"name":"store_mode","label":"存储模式","default":"db","required":true,"type":"select","options":[{"value":"db","label":"db（MySQL，自动建库建表）"},{"value":"file","label":"file（本地文件，零依赖）"}]},{"name":"db_conn","label":"MySQL 连接（选平台连接，留空则手动填写地址）","default":"","required":false,"type":"mysql","show_if":{"field":"store_mode","in":["db"]}},{"name":"db_host","label":"MySQL 地址（host[:port]，或改用平台连接）","default":"","required":true,"show_if":{"field":"store_mode","in":["db"]}},{"name":"db_port","label":"MySQL 端口（自动带出，默认 3306）","default":"3306","required":true,"type":"hidden"},{"name":"db_admin_user","label":"MySQL 管理员账号","default":"root","required":false,"show_if":{"field":"store_mode","in":["db"]}},{"name":"db_admin_password","label":"MySQL 管理员密码（复用平台连接时自动带出）","default":"","required":false,"show_if":{"field":"store_mode","in":["db"]}},{"name":"db_username","label":"数据库账号","default":"seata","required":false,"show_if":{"field":"store_mode","in":["db"]}},{"name":"db_password","label":"数据库密码（留空自动生成）","default":"","required":false,"show_if":{"field":"store_mode","in":["db"]}},{"name":"console_user","label":"控制台用户名","default":"seata","required":true},{"name":"console_password","label":"控制台密码","default":"seata","required":true},{"name":"security_secret_key","label":"安全密钥（留空＝Seata 官方默认值；客户端须一致）","default":"","required":false},{"name":"port","label":"事务服务端口","default":"8091","required":true},{"name":"console_port","label":"控制台端口","default":"7091","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/seata","required":true},{"name":"java_opts","label":"JVM 参数","default":"-Xms1024m -Xmx1024m","required":true},{"name":"image","label":"镜像","default":"apache/seata-server:latest","required":true},{"name":"client_image","label":"MySQL 客户端镜像","default":"mysql:8.0","required":false,"type":"hidden"}]`,
		path:        "builtin/install-seata.sh",
		assets:      map[string]string{"SEATA_SQL": "builtin/seata-schema.sql"},
		tags:        `["分布式事务"]`,
		services:    `[{"name":"Seata 控制台","url":"http://{{ip}}:{{console_port}}","web":true}]`,
	},
	{
		name:        "部署 DragonflyDB",
		description: "docker compose 部署 DragonflyDB（Redis 兼容的高性能缓存数据库，生成 compose.yml 落盘）：密码认证、默认快照持久化、middleware_net 共享网络、数据目录持久化。依赖 Docker。",
		category:    "数据库",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"端口","default":"6379","required":true},{"name":"password","label":"访问密码","default":"","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/dragonfly","required":true},{"name":"image","label":"镜像","default":"docker.dragonflydb.io/dragonflydb/dragonfly:v1.20.0","required":true}]`,
		services:    `[{"name":"DragonflyDB","url":"redis://{{ip}}:{{port}}","web":false}]`,
		path:        "builtin/install-dragonfly.sh",
		tags:        `["缓存"]`,
	},
	{
		name:        "部署 ClickHouse",
		description: "docker compose 部署 ClickHouse 单节点（生成 compose.yml 落盘）：默认库/账号密码、middleware_net 共享网络、数据与日志目录持久化。HTTP 8123 / 原生 TCP 9000。依赖 Docker。",
		category:    "数据库",
		requires:    requiresDocker,
		variables:   `[{"name":"http_port","label":"HTTP 端口","default":"8123","required":true},{"name":"tcp_port","label":"原生端口","default":"9000","required":true},{"name":"username","label":"账号","default":"default","required":true},{"name":"password","label":"密码","default":"","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/clickhouse","required":true},{"name":"image","label":"镜像","default":"clickhouse/clickhouse-server:23.11","required":true}]`,
		services:    `[{"name":"ClickHouse HTTP","url":"http://{{ip}}:{{http_port}}","web":true}]`,
		path:        "builtin/install-clickhouse.sh",
		tags:        `["分析","OLAP"]`,
	},
	{
		name:        "部署 MinIO",
		description: "docker compose 部署 MinIO（S3 兼容对象存储，生成 compose.yml 落盘）：root 账号密码、middleware_net 共享网络、数据目录持久化。API 9000 / 控制台 9001。依赖 Docker。",
		category:    "对象存储",
		requires:    requiresDocker,
		variables:   `[{"name":"api_port","label":"API 端口","default":"9000","required":true},{"name":"console_port","label":"控制台端口","default":"9001","required":true},{"name":"root_user","label":"访问账号","default":"admin","required":true},{"name":"root_password","label":"访问密码（≥8位）","default":"","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/minio","required":true},{"name":"image","label":"镜像","default":"minio/minio:latest","required":true}]`,
		tags:        `["对象存储"]`,
		services:    `[{"name":"MinIO 控制台","url":"http://{{ip}}:{{console_port}}","web":true}]`,
		path:        "builtin/install-minio.sh",
	},
	{
		name:        "部署 RocketMQ NameServer",
		description: "部署 RocketMQ NameServer 节点（compose + middleware_net，data/logs 持久化）。可多台/多实例组成 namesrv 集群；部署后把全部 namesrv 的 ip:9876 汇总为逗号列表填入各 broker 的 namesrvAddr。依赖 Docker。",
		category:    "消息队列",
		requires:    requiresDocker,
		variables:   `[{"name":"ns_name","label":"namesrv 实例名","default":"namesrv1","required":true},{"name":"port","label":"监听端口","default":"9876","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/rocketmq-ns","required":true},{"name":"image","label":"镜像","default":"apache/rocketmq:4.9.7","required":true}]`,
		services:    `[]`,
		path:        "stacks/rocketmq/scripts/namesrv.sh",
	},
	{
		name:        "部署 RocketMQ Broker 节点",
		description: "部署 RocketMQ Broker 节点（host 网络，brokerIP1 自动取宿主机 IP）：broker_id=0 为 Master，同组(same broker_name) 非 0 为 Slave 组成主备。namesrvAddr 填集群全部 namesrv 的 ip:9876 逗号分隔。先部署 namesrv 与全部 broker。依赖 Docker。",
		category:    "消息队列",
		requires:    requiresDocker,
		variables:   `[{"name":"cluster_name","label":"集群名","default":"DefaultCluster","required":true},{"name":"broker_name","label":"broker 组名(主备同组同名)","default":"broker-a","required":true},{"name":"broker_id","label":"broker id(0=master,>0=slave)","default":"0","required":true},{"name":"broker_port","label":"broker 端口","default":"10911","required":true},{"name":"namesrv_addr","label":"namesrv 地址 ip:9876 逗号分隔","default":"","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/rocketmq-broker","required":true},{"name":"image","label":"镜像","default":"apache/rocketmq:4.9.7","required":true}]`,
		services:    `[]`,
		path:        "stacks/rocketmq/scripts/broker.sh",
	},
	{
		name:        "部署 RabbitMQ 集群节点",
		description: "部署 RabbitMQ 集群节点（compose + middleware_net，统一 RABBITMQ_ERLANG_COOKIE、hostname）：is_bootstrap=true 初始化首节点；false 时就绪后自动 rabbitmqctl join_cluster 加入，失败自动恢复独立并提示排查。可选延迟队列插件（delayed_plugin=true 时优先使用平台资产，缺失时从 GitHub 下载 .ez 并启用）；自建镜像仓库在部署向导的「镜像源」处选择 hub 镜像主机（引擎会把 image 改写为该仓库前缀并预热），与套件部署同一套链路。编译：先首节点，其余填 join_cluster_host=rabbit@首节点名。依赖 Docker。",
		category:    "消息队列",
		requires:    requiresDocker,
		variables:   `[{"name":"node_name","label":"节点名","default":"rabbit-node-1","required":true},{"name":"amqp_port","label":"AMQP 端口","default":"5672","required":true},{"name":"mgmt_port","label":"管理端口","default":"15672","required":true},{"name":"erlang_cookie","label":"Erlang cookie(全节点必须一致)","default":"","required":true},{"name":"admin_user","label":"管理账号","default":"admin","required":false},{"name":"admin_pass","label":"管理密码","default":"","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/rabbitmq","required":true},{"name":"is_bootstrap","label":"是否集群首节点(true/false)","default":"false","required":true},{"name":"join_cluster_host","label":"加入目标节点 rabbit@host","default":"","required":false},{"name":"delayed_plugin","label":"安装延迟队列插件(true/false)","default":"false","required":false},{"name":"image","label":"镜像","default":"rabbitmq:3.13-management","required":true}]`,
		services:    `[{"name":"RabbitMQ 管理台","url":"http://{{ip}}:{{mgmt_port}}","web":true}]`,
		path:        "stacks/rabbitmq/scripts/node.sh",
	},
	{
		name:        "部署 Manticore Search",
		description: "docker compose 部署 Manticore Search（MySQL 协议兼容的全文搜索/分析引擎，生成 compose.yml 落盘）：9306 MySQL 协议 / 9308 HTTP API、data 目录持久化、ulimit 调优。SQL 客户端经 mysql 协议直连，HTTP 走 /sql 端点。依赖 Docker。",
		category:    "数据库",
		requires:    requiresDocker,
		variables:   `[{"name":"sql_port","label":"MySQL 协议端口","default":"9306","required":true},{"name":"http_port","label":"HTTP API 端口","default":"9308","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/manticore","required":true},{"name":"image","label":"镜像","default":"manticoresearch/manticore:6.3.8","required":true}]`,
		tags:        `["搜索","分析"]`,
		services:    `[{"name":"Manticore MySQL 协议","url":"mysql://{{ip}}:{{sql_port}}","web":false},{"name":"Manticore HTTP API","url":"http://{{ip}}:{{http_port}}","web":true}]`,
		path:        "builtin/install-manticore.sh",
	},
	{
		name:        "部署 InfluxDB",
		description: "docker compose 部署 InfluxDB v2 时序数据库（生成 compose.yml 落盘）：首次启动自动初始化（用户/组织/桶/All-Access Token，已有数据则跳过初始化）、8086 单端口（UI+API）、data 与 config 分离持久化。Token 留空自动生成并打印。依赖 Docker。",
		category:    "数据库",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"监听端口","default":"8086","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/influxdb","required":true},{"name":"admin_username","label":"管理员用户名","default":"admin","required":true},{"name":"admin_password","label":"管理员密码","default":"","required":true},{"name":"org","label":"组织名","default":"default","required":true},{"name":"bucket","label":"初始数据桶","default":"data","required":true},{"name":"admin_token","label":"管理员 Token（留空自动生成）","default":"","required":false},{"name":"image","label":"镜像","default":"influxdb:2.7","required":true}]`,
		tags:        `["时序"]`,
		services:    `[{"name":"InfluxDB UI","url":"http://{{ip}}:{{port}}","web":true}]`,
		path:        "builtin/install-influxdb.sh",
	},
	{
		name:        "部署 SFTP",
		description: "docker compose 部署 SFTP 文件服务（atmoz/sftp，OpenSSH internal-sftp：只许文件传输、不给 shell）：多用户密码认证、每用户 chroot 隔离只能看见自己的 upload 目录、数据目录持久化。用户清单格式「用户名:密码:uid」英文逗号分隔（如 alice:Pass1234:1001,bob:Pass5678:1002）；改用户后重跑本模板即生效。依赖 Docker。",
		category:    "工具",
		requires:    requiresDocker,
		variables:   `[{"name":"users","label":"用户清单(用户名:密码:uid，逗号分隔)","default":"","required":true},{"name":"port","label":"SFTP 端口","default":"2222","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/sftp","required":true},{"name":"image","label":"镜像","default":"atmoz/sftp:alpine","required":true}]`,
		services:    `[{"name":"SFTP","url":"sftp://{{ip}}:{{port}}","web":false}]`,
		path:        "builtin/install-sftp.sh",
	},
	{
		name:        "部署 Certd",
		description: "docker compose 部署 Certd 证书自动申请与部署平台（生成 compose.yml 落盘）：HTTP/HTTPS 双端口、数据目录持久化（数据库与证书都在该目录，请定期备份）、东八时区、watchtower 自动更新标签。忘记管理员密码可将「重置管理员密码」设为 yes 重建容器，密码重置为 123456（登录后请改回 no 重跑）。依赖 Docker。",
		category:    "工具",
		requires:    requiresDocker,
		variables:   `[{"name":"port","label":"HTTP 端口","default":"7001","required":true},{"name":"https_port","label":"HTTPS 端口","default":"7002","required":true},{"name":"home_dir","label":"数据目录（证书与数据库，请定期备份）","default":"/data/certd","required":true},{"name":"reset_admin_passwd","label":"重置管理员密码(yes/no)","default":"no","required":true},{"name":"image","label":"镜像","default":"registry.cn-shenzhen.aliyuncs.com/handsfree/certd:latest","required":true}]`,
		services:    `[{"name":"Certd 控制台","url":"http://{{ip}}:{{port}}","web":true}]`,
		path:        "builtin/install-certd.sh",
	},
	{
		name:        "部署 Higress",
		description: "docker compose 部署 Higress All-in-One（网关与控制台打包在同一镜像，生成 compose.yml 落盘）：8080 HTTP / 8443 HTTPS 网关入口、8001 控制台，配置经 /data 卷持久化，接入 middleware_net 共享网络，三个端口均可在第三步调整。首次访问控制台需初始化管理员账号。注意：官方将 All-in-One/Standalone 模式定位为本地测试场景、未在大规模生产验证，生产环境建议使用 K8s + Helm 云原生部署。依赖 Docker。",
		category:    "Web·网关",
		requires:    requiresDocker,
		variables:   `[{"name":"http_port","label":"网关 HTTP 端口","default":"8080","required":true},{"name":"https_port","label":"网关 HTTPS 端口","default":"8443","required":true},{"name":"console_port","label":"控制台端口","default":"8001","required":true},{"name":"home_dir","label":"服务主目录","default":"/data/higress","required":true},{"name":"image","label":"镜像","default":"higress-registry.cn-hangzhou.cr.aliyuncs.com/higress/all-in-one:latest","required":true}]`,
		path:        "builtin/install-higress.sh",
		tags:        `["网关"]`,
		services:    `[{"name":"Higress 控制台","url":"http://{{ip}}:{{console_port}}","web":true},{"name":"Higress 网关 HTTP","url":"http://{{ip}}:{{http_port}}","web":false},{"name":"Higress 网关 HTTPS","url":"https://{{ip}}:{{https_port}}","web":false}]`,
	},

	// ===== K8s（target=k8s）：在控制面节点生成 manifest.yaml 并 kubectl apply =====
	// 与主机模板共用同一套渲染/配置覆盖/前置检查/日志链路，差别只在脚本产物。
	{
		name:        "K8s · 安装客户端",
		description: "在控制面节点安装 kubectl（官方源优先、阿里云镜像兜底），自动探测 /etc/kubernetes/admin.conf 或 ~/.kube/config 并复制到 ~/.kube/config，后续 kubectl 免指定 kubeconfig。已安装且主次版本一致则跳过。",
		category:    "工具",
		target:      "k8s",
		variables:   `[{"name":"version","label":"kubectl 版本（留空=自动探测集群版本）","default":"","required":false},{"name":"install_dir","label":"安装目录","default":"/usr/local/bin","required":true},{"name":"kubeconfig","label":"kubeconfig 路径（留空=自动探测）","default":"","required":false}]`,
		path:        "builtin/install-k8s-client.sh",
	},
	{
		name:        "K8s · 集群体检",
		description: "只读检查集群是否具备装中间件的条件：版本、节点与可分配资源、StorageClass（没有默认 SC 时 PVC 会永久 Pending）、IngressClass、CNI、已占用的 NodePort。装任何 K8s 模板前先跑一次。",
		category:    "工具",
		target:      "k8s",
		variables:   `[]`,
		path:        "builtin/install-k8s-check.sh",
	},
	{
		name:        "K8s · 准备命名空间",
		description: "创建命名空间（幂等）并在指定根目录下建好同名目录；填写镜像仓库地址与账号后自动创建 imagePullSecret 并挂到 default ServiceAccount，避免私有仓库镜像 ImagePullBackOff。",
		category:    "工具",
		target:      "k8s",
		variables:   `[{"name":"namespace","label":"命名空间","default":"middleware","required":true},{"name":"root_dir","label":"保存根目录（留空=不建目录）","default":"/data/k8s-apps","required":false},{"name":"registry_server","label":"镜像仓库地址（留空=跳过）","default":"","required":false},{"name":"registry_username","label":"仓库账号","default":"","required":false},{"name":"registry_password","label":"仓库密码","default":"","required":false}]`,
		path:        "builtin/install-k8s-namespace.sh",
	},
	{
		name:        "K8s · 部署 Redis",
		description: "在 K8s 集群部署 Redis（StatefulSet）：清单按「根目录/命名空间/应用名」落盘到控制面，密码走 Secret 不写进 manifest，redis.conf 走 ConfigMap（可整段覆盖），PVC 持久化。访问入口两档：expose=yes 走 NodePort（端口留空则由集群自动分配，避免与已占用端口冲突）；expose=no 只给 ClusterIP，仅集群内可达。apply 幂等，改镜像或配置重跑即滚动更新。",
		category:    "数据库",
		target:      "k8s",
		requires:    `[{"check":"command -v kubectl >/dev/null 2>&1","hint":"此模板须在 K8s 控制面节点执行，请先执行「K8s · 安装客户端」模板"},{"check":"kubectl get storageclass -o name 2>/dev/null | grep -q .","hint":"集群没有 StorageClass，StatefulSet 的 PVC 会一直 Pending；请先配置存储或执行「K8s · 集群体检」确认"}]`,
		variables:   `[{"name":"root_dir","label":"保存根目录","default":"/data/k8s-apps","required":true},{"name":"namespace","label":"命名空间","default":"middleware","required":true},{"name":"app_name","label":"应用名（决定资源名与目录名）","default":"redis","required":true},{"name":"image","label":"镜像","default":"redis:7.2","required":true},{"name":"password","label":"访问密码","default":"","required":true},{"name":"expose","label":"对外暴露 yes=NodePort / no=仅集群内","default":"yes","required":true},{"name":"node_port","label":"NodePort（留空=集群自动分配，不占固定端口）","default":"","required":false},{"name":"storage","label":"数据盘大小","default":"10Gi","required":true},{"name":"storage_class","label":"StorageClass（留空=集群默认）","default":"","required":false},{"name":"req_cpu","label":"CPU 请求","default":"100m","required":true},{"name":"req_mem","label":"内存请求","default":"256Mi","required":true},{"name":"limit_mem","label":"内存上限","default":"1Gi","required":true}]`,
		tags:        `["缓存"]`,
		services:    `[{"name":"Redis (K8s)","url":"redis://{{ip}}:{{node_port}}","web":false}]`,
		configs:     `[{"key":"redis_conf","label":"配置文件 redis.conf","file":"{{root_dir}}/{{namespace}}/{{app_name}}/configs/redis.conf","hint":"默认开启 AOF 与常规快照策略；粘贴完整 redis.conf 将整段覆盖。密码由 Secret 注入，请不要写进配置文件","required":false}]`,
		path:        "builtin/install-k8s-redis.sh",
	},
	{
		name:        "K8s · 部署 MySQL",
		description: "在 K8s 集群部署 MySQL（StatefulSet）：my.cnf 挂到 /etc/mysql/conf.d 与镜像默认配置叠加（可整段覆盖），root 密码走 Secret，MYSQL_ROOT_HOST=% 允许集群内任意 Pod 连接。访问入口两档：expose=yes 走 NodePort（端口留空则集群自动分配）；expose=no 只给 ClusterIP。",
		category:    "数据库",
		target:      "k8s",
		requires:    `[{"check":"command -v kubectl >/dev/null 2>&1","hint":"此模板须在 K8s 控制面节点执行，请先执行「K8s · 安装客户端」模板"},{"check":"kubectl get storageclass -o name 2>/dev/null | grep -q .","hint":"集群没有 StorageClass，StatefulSet 的 PVC 会一直 Pending；请先配置存储或执行「K8s · 集群体检」确认"}]`,
		variables:   `[{"name":"root_dir","label":"保存根目录","default":"/data/k8s-apps","required":true},{"name":"namespace","label":"命名空间","default":"middleware","required":true},{"name":"app_name","label":"应用名（决定资源名与目录名）","default":"mysql","required":true},{"name":"image","label":"镜像","default":"mysql:8.0","required":true},{"name":"root_password","label":"root 密码（仅首次初始化生效）","default":"","required":true},{"name":"buffer_pool","label":"innodb_buffer_pool_size","default":"512M","required":true},{"name":"expose","label":"对外暴露 yes=NodePort / no=仅集群内","default":"yes","required":true},{"name":"node_port","label":"NodePort（留空=集群自动分配，不占固定端口）","default":"","required":false},{"name":"storage","label":"数据盘大小","default":"20Gi","required":true},{"name":"storage_class","label":"StorageClass（留空=集群默认）","default":"","required":false},{"name":"req_cpu","label":"CPU 请求","default":"500m","required":true},{"name":"req_mem","label":"内存请求","default":"1Gi","required":true},{"name":"limit_mem","label":"内存上限","default":"2Gi","required":true}]`,
		tags:        `["关系型"]`,
		services:    `[{"name":"MySQL (K8s)","url":"mysql://{{ip}}:{{node_port}}","web":false}]`,
		configs:     `[{"key":"my_cnf","label":"配置文件 my.cnf","file":"{{root_dir}}/{{namespace}}/{{app_name}}/configs/my.cnf","hint":"默认 utf8mb4 / +8 时区 / 关闭 binlog；粘贴完整 my.cnf 将整段覆盖。root 密码由 Secret 注入，不要写进配置文件","required":false}]`,
		path:        "builtin/install-k8s-mysql.sh",
	},
	{
		name:        "K8s · 部署 PostgreSQL",
		description: "在 K8s 集群部署 PostgreSQL（StatefulSet）：PGDATA 指向数据盘子目录（避免挂载点 lost+found 导致 initdb 失败），账号/库名/密码走变量与 Secret，max_connections 与 shared_buffers 可调。访问入口两档：expose=yes 走 NodePort（端口留空则集群自动分配）；expose=no 只给 ClusterIP。",
		category:    "数据库",
		target:      "k8s",
		requires:    `[{"check":"command -v kubectl >/dev/null 2>&1","hint":"此模板须在 K8s 控制面节点执行，请先执行「K8s · 安装客户端」模板"},{"check":"kubectl get storageclass -o name 2>/dev/null | grep -q .","hint":"集群没有 StorageClass，StatefulSet 的 PVC 会一直 Pending；请先配置存储或执行「K8s · 集群体检」确认"}]`,
		variables:   `[{"name":"root_dir","label":"保存根目录","default":"/data/k8s-apps","required":true},{"name":"namespace","label":"命名空间","default":"middleware","required":true},{"name":"app_name","label":"应用名（决定资源名与目录名）","default":"postgres","required":true},{"name":"image","label":"镜像","default":"postgres:16","required":true},{"name":"postgres_user","label":"数据库账号","default":"postgres","required":true},{"name":"postgres_password","label":"数据库密码（仅首次初始化生效）","default":"","required":true},{"name":"postgres_db","label":"初始数据库名","default":"postgres","required":true},{"name":"max_conn","label":"max_connections","default":"200","required":true},{"name":"shared_buffers","label":"shared_buffers","default":"256MB","required":true},{"name":"expose","label":"对外暴露 yes=NodePort / no=仅集群内","default":"yes","required":true},{"name":"node_port","label":"NodePort（留空=集群自动分配，不占固定端口）","default":"","required":false},{"name":"storage","label":"数据盘大小","default":"20Gi","required":true},{"name":"storage_class","label":"StorageClass（留空=集群默认）","default":"","required":false},{"name":"req_cpu","label":"CPU 请求","default":"500m","required":true},{"name":"req_mem","label":"内存请求","default":"1Gi","required":true},{"name":"limit_mem","label":"内存上限","default":"2Gi","required":true}]`,
		tags:        `["关系型"]`,
		services:    `[{"name":"PostgreSQL (K8s)","url":"postgres://{{ip}}:{{node_port}}","web":false}]`,
		path:        "builtin/install-k8s-postgres.sh",
	},
	{
		name:        "K8s · 部署 MinIO",
		description: "在 K8s 集群部署 MinIO（StatefulSet）：9000 对象存储 API + 9001 控制台，账号密码走 Secret，数据盘持久化。访问入口两档：expose=yes 时 API 走 NodePort（端口留空则集群自动分配），控制台端口始终由集群分配；expose=no 只给 ClusterIP。两个实际端口都写进部署目录的 endpoint.txt。",
		category:    "对象存储",
		target:      "k8s",
		requires:    `[{"check":"command -v kubectl >/dev/null 2>&1","hint":"此模板须在 K8s 控制面节点执行，请先执行「K8s · 安装客户端」模板"},{"check":"kubectl get storageclass -o name 2>/dev/null | grep -q .","hint":"集群没有 StorageClass，StatefulSet 的 PVC 会一直 Pending；请先配置存储或执行「K8s · 集群体检」确认"}]`,
		variables:   `[{"name":"root_dir","label":"保存根目录","default":"/data/k8s-apps","required":true},{"name":"namespace","label":"命名空间","default":"middleware","required":true},{"name":"app_name","label":"应用名（决定资源名与目录名）","default":"minio","required":true},{"name":"image","label":"镜像","default":"minio/minio:latest","required":true},{"name":"root_user","label":"访问账号（至少 3 位）","default":"admin","required":true},{"name":"root_password","label":"访问密码（至少 8 位）","default":"","required":true},{"name":"expose","label":"对外暴露 yes=NodePort / no=仅集群内","default":"yes","required":true},{"name":"node_port","label":"API NodePort（留空=集群自动分配）","default":"","required":false},{"name":"storage","label":"数据盘大小","default":"50Gi","required":true},{"name":"storage_class","label":"StorageClass（留空=集群默认）","default":"","required":false},{"name":"req_cpu","label":"CPU 请求","default":"200m","required":true},{"name":"req_mem","label":"内存请求","default":"512Mi","required":true},{"name":"limit_mem","label":"内存上限","default":"2Gi","required":true}]`,
		tags:        `["对象存储"]`,
		services:    `[{"name":"MinIO S3 (K8s)","url":"http://{{ip}}:{{node_port}}","web":false}]`,
		path:        "builtin/install-k8s-minio.sh",
	},
	{
		name:        "K8s · 部署 RabbitMQ",
		description: "在 K8s 集群部署 RabbitMQ（management 版 StatefulSet）：5672 AMQP + 15672 管理台，rabbitmq.conf 走 ConfigMap 可整段覆盖，管理员账号走 Secret，fsGroup 999 保证数据盘可写。访问入口两档：expose=yes 时 AMQP 走 NodePort（端口留空则集群自动分配），管理台端口始终由集群分配；expose=no 只给 ClusterIP。延迟队列插件需另存副本后在 initContainer 里装。",
		category:    "消息队列",
		target:      "k8s",
		requires:    `[{"check":"command -v kubectl >/dev/null 2>&1","hint":"此模板须在 K8s 控制面节点执行，请先执行「K8s · 安装客户端」模板"},{"check":"kubectl get storageclass -o name 2>/dev/null | grep -q .","hint":"集群没有 StorageClass，StatefulSet 的 PVC 会一直 Pending；请先配置存储或执行「K8s · 集群体检」确认"}]`,
		variables:   `[{"name":"root_dir","label":"保存根目录","default":"/data/k8s-apps","required":true},{"name":"namespace","label":"命名空间","default":"middleware","required":true},{"name":"app_name","label":"应用名（决定资源名与目录名）","default":"rabbitmq","required":true},{"name":"image","label":"镜像","default":"rabbitmq:3.11-management","required":true},{"name":"username","label":"管理员用户名","default":"root","required":true},{"name":"password","label":"管理员密码（仅首次初始化生效）","default":"","required":true},{"name":"expose","label":"对外暴露 yes=NodePort / no=仅集群内","default":"yes","required":true},{"name":"node_port","label":"AMQP NodePort（留空=集群自动分配）","default":"","required":false},{"name":"storage","label":"数据盘大小","default":"10Gi","required":true},{"name":"storage_class","label":"StorageClass（留空=集群默认）","default":"","required":false},{"name":"req_cpu","label":"CPU 请求","default":"200m","required":true},{"name":"req_mem","label":"内存请求","default":"512Mi","required":true},{"name":"limit_mem","label":"内存上限","default":"1Gi","required":true}]`,
		services:    `[{"name":"RabbitMQ AMQP (K8s)","url":"amqp://{{ip}}:{{node_port}}","web":false}]`,
		configs:     `[{"key":"rabbitmq_conf","label":"配置文件 rabbitmq.conf","file":"{{root_dir}}/{{namespace}}/{{app_name}}/configs/rabbitmq.conf","hint":"挂到 /etc/rabbitmq/conf.d/10-defaults.conf；粘贴完整 rabbitmq.conf 将整段覆盖","required":false}]`,
		path:        "builtin/install-k8s-rabbitmq.sh",
	},
}

// loadBuiltinScript 读取模板脚本并注入其引用的资源占位符。
func loadBuiltinScript(t builtinTemplate) (string, error) {
	b, err := builtinFS.ReadFile(t.path)
	if err != nil {
		return "", err
	}
	script := string(b)
	if script == "" {
		return "", errors.New("empty builtin script: " + t.path)
	}
	for key, asset := range t.assets {
		c, err := builtinFS.ReadFile(asset)
		if err != nil {
			return "", err
		}
		script = strings.ReplaceAll(script, "@@"+key+"@@", string(c))
	}
	return script, nil
}

// seedBuiltinTemplates 预置内置模板（幂等，按 name 去重）。
// 内置模板随版本演进：脚本有变化时原地刷新（内置模板 UI 只读，不存在覆盖用户修改的问题）；
// 已不在当前内置列表中的历史内置模板会被清理。
func seedBuiltinTemplates(db *sql.DB) error {
	scripts := make(map[string]string, len(builtinTemplates))
	for _, t := range builtinTemplates {
		s, err := loadBuiltinScript(t)
		if err != nil {
			return err
		}
		scripts[t.name] = s
	}

	// 清理历史版本遗留的内置模板。
	// 已被部署任务/定时任务引用的模板受外键约束不可硬删，降级为普通模板保留（历史可追溯）；
	// 无引用的直接删除。
	names := make([]string, len(builtinTemplates))
	args := make([]interface{}, len(builtinTemplates))
	for i, t := range builtinTemplates {
		names[i] = t.name
		args[i] = t.name
	}
	if _, err := db.Exec(
		`UPDATE deploy_templates SET is_builtin=0
		WHERE is_builtin=1 AND name NOT IN (`+strings.Repeat("?,", len(args)-1)+`?)
		AND (EXISTS(SELECT 1 FROM deploy_tasks t WHERE t.template_id=deploy_templates.id)
		  OR EXISTS(SELECT 1 FROM deploy_schedules s WHERE s.template_id=deploy_templates.id))`, args...,
	); err != nil {
		return err
	}
	if _, err := db.Exec(
		`DELETE FROM deploy_templates WHERE is_builtin=1 AND name NOT IN (`+strings.Repeat("?,", len(args)-1)+"?)", args...,
	); err != nil {
		return err
	}

	for _, t := range builtinTemplates {
		var exists int
		if err := db.QueryRow(`SELECT COUNT(*) FROM deploy_templates WHERE name=?`, t.name).Scan(&exists); err != nil {
			return err
		}
		script := scripts[t.name]
		// services/requires 为空的模板统一落 '[]'：空字符串会使 json.RawMessage 序列化失败，导致列表接口 500
		services := t.services
		if services == "" {
			services = "[]"
		}
		requires := t.requires
		if requires == "" {
			requires = "[]"
		}
		configs := t.configs
		if configs == "" {
			configs = "[]"
		}
		tags := t.tags
		if tags == "" {
			tags = "[]"
		}
		// assets 同样落 '[]'：前端按数组长度判断「该模板是否需要离线资产」
		assets := t.needAssets
		if assets == "" {
			assets = "[]"
		}
		// target 空值落 'host'：存量内置模板全部是主机部署，显式写入以与列默认值保持一致
		target := t.target
		if target == "" {
			target = "host"
		}
		if exists > 0 {
			var curScript, curVars, curServices, curRequires, curConfigs, curCat, curTarget, curTags, curAssets string
			if err := db.QueryRow(`SELECT script, variables, services, requires, configs, category, target, tags, assets FROM deploy_templates WHERE name=? AND is_builtin=1`, t.name).Scan(&curScript, &curVars, &curServices, &curRequires, &curConfigs, &curCat, &curTarget, &curTags, &curAssets); err == nil && (curScript != script || curVars != t.variables || curServices != services || curRequires != requires || curConfigs != configs || curCat != t.category || curTarget != target || curTags != tags || curAssets != assets) {
				if _, err := db.Exec(
					`UPDATE deploy_templates SET description=?, script=?, variables=?, services=?, requires=?, configs=?, category=?, target=?, tags=?, assets=?, updated_at=datetime('now','localtime') WHERE name=? AND is_builtin=1`,
					t.description, script, t.variables, services, requires, configs, t.category, target, tags, assets, t.name,
				); err != nil {
					return err
				}
			}
			continue
		}
		_, err := db.Exec(
			`INSERT INTO deploy_templates(name, description, script, variables, services, requires, configs, category, target, tags, assets, is_builtin) VALUES(?,?,?,?,?,?,?,?,?,?,?,1)`,
			t.name, t.description, script, t.variables, services, requires, configs, t.category, target, tags, assets,
		)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
	}
	return nil
}
