// dbconn.go 部署脚本的「数据库目标」解析。
//
// 这里刻意只做一件事，但必须是唯一做这件事的地方：
//
//	平台 MySQL 连接（db_conn，值为连接 ID）是唯一事实来源 → 展开成脚本消费的结构化字段。
//
// 展开结果固定为四个键，脚本不再自己解析任何东西：
//
//	db_host           裸主机（不带端口）
//	db_port           端口（数字字符串，默认 3306）
//	db_admin_user     管理员账号（选了连接时来自连接，手填时就是表单值）
//	db_admin_password 管理员密码（仅渲染期可见，不写回任务参数，不经过前端）
//
// 历史包袱只有一处：老任务的 db_host 可能写成 "host:port"，这里一次性拆开并写回，
// 所以 script 里永远不出现 ${HOST##*:} 这种兼容代码 —— 之前正是每个脚本各拆一遍，
// 拆漏了一步（只取了端口没去掉主机名里的端口）才拼出 ip:3306:3306。
//
// 四个消费路径（部署执行 / 部署前置校验 / 套件流水线 / 编排引擎）都调用本函数，
// 前端只负责选出 db_conn，不再把连接摊平成 "host:port" 文本塞进 db_host。
package shared

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"infra-ops/common/crypto"
	"infra-ops/store/repo"
)

// 部署脚本约定的 MySQL 变量名（套件蓝图与部署模板共用同一套）。
const (
	VarMySQLConn       = "db_conn"           // Type=mysql 选择器：平台连接 ID；空 = 手动填写
	VarDBHost          = "db_host"           // 裸主机，脚本必填
	VarDBPort          = "db_port"           // 端口，默认 DefaultMySQLPort
	VarDBAdminUser     = "db_admin_user"     // 建库/建账号用的管理员账号
	VarDBAdminPassword = "db_admin_password" // 管理员密码（仅渲染期可见）
)

// DefaultMySQLPort 未显式给出端口时的默认值。
const DefaultMySQLPort = 3306

// ApplyMySQLConn 把「选中的平台连接」或「手填地址」收敛成脚本唯一消费的四个变量。
//
// 返回的是参数副本：调用方手里的落库参数不受影响，db_conn 仍是连接 ID。
func ApplyMySQLConn(params map[string]string, mysqlRepo *repo.MySQLRepo, cryptoS *crypto.Service) (map[string]string, error) {
	out := make(map[string]string, len(params)+4)
	for k, v := range params {
		out[k] = v
	}

	host := strings.TrimSpace(out[VarDBHost])
	port := strings.TrimSpace(out[VarDBPort])

	if raw := strings.TrimSpace(out[VarMySQLConn]); raw != "" {
		conn, err := loadMySQLConn(raw, mysqlRepo, cryptoS)
		if err != nil {
			return nil, err
		}
		host, port = conn.host, strconv.Itoa(conn.port)
		out[VarDBAdminUser] = conn.user
		out[VarDBAdminPassword] = conn.password
	}

	// 手填地址（含老任务的 host:port 写法）在这里拆一次，脚本侧零解析
	h, p := SplitMySQLHostPort(host, port)
	out[VarDBHost] = h
	out[VarDBPort] = p
	return out, nil
}

// mysqlConnTarget 从连接记录里取出的目标信息（密码已解密）。
type mysqlConnTarget struct {
	host     string
	port     int
	user     string
	password string
}

// loadMySQLConn 按连接 ID 读出目标信息：连接不存在 / 未填地址 / 解密失败都在这里报错，
// 错误文案面向使用者（告诉他去改哪一个连接），而不是把 repo 错误原样抛给前端。
func loadMySQLConn(raw string, mysqlRepo *repo.MySQLRepo, cryptoS *crypto.Service) (mysqlConnTarget, error) {
	if mysqlRepo == nil || cryptoS == nil {
		return mysqlConnTarget{}, fmt.Errorf("平台 MySQL 连接不可用，请改为手动填写数据库地址")
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return mysqlConnTarget{}, fmt.Errorf("MySQL 连接参数不合法（%s），请重新选择", raw)
	}
	conn, err := mysqlRepo.GetByID(id)
	if err != nil {
		return mysqlConnTarget{}, fmt.Errorf("读取 MySQL 连接失败: %w", err)
	}
	if conn == nil {
		return mysqlConnTarget{}, fmt.Errorf("所选 MySQL 连接不存在（id=%d），请重新选择或改为手动填写", id)
	}
	host := strings.TrimSpace(conn.Host)
	if host == "" {
		return mysqlConnTarget{}, fmt.Errorf("所选 MySQL 连接「%s」未填写主机地址", conn.Name)
	}
	pw, err := cryptoS.Decrypt(conn.EncryptedSecret)
	if err != nil {
		return mysqlConnTarget{}, fmt.Errorf("解密 MySQL 连接「%s」的密码失败", conn.Name)
	}
	port := conn.Port
	if port <= 0 {
		port = DefaultMySQLPort
	}
	// 连接里也可能被人填成 "host:port"：同样走一次拆分，保持出口唯一
	host, portStr := SplitMySQLHostPort(host, strconv.Itoa(port))
	p, _ := strconv.Atoi(portStr)
	return mysqlConnTarget{
		host:     host,
		port:     p,
		user:     strings.TrimSpace(conn.Username),
		password: string(pw),
	}, nil
}

// SplitMySQLHostPort 把 "host" / "host:port" / "[v6]:port" 统一成（裸主机, 端口字符串）。
//
// 只在这一层做兼容：db_host 附带端口是历史写法（也是使用者的习惯），
// 但脚本拿到的一律是拆分后的两个独立值。
func SplitMySQLHostPort(host, port string) (string, string) {
	host = strings.TrimSpace(host)
	port = strings.TrimSpace(port)

	if h, p, err := net.SplitHostPort(host); err == nil {
		host = h
		if _, e := strconv.Atoi(p); e == nil {
			port = p
		}
	} else if strings.HasSuffix(host, ":") {
		// "1.2.3.4:"：端口为空，把尾冒号去掉
		host = strings.TrimSuffix(host, ":")
	}

	if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
		port = strconv.Itoa(DefaultMySQLPort)
	}
	return host, port
}

// HasMySQLTarget 判断渲染参数里是否给出了数据库目标（选连接或手填地址）。
// 供创建前的前置校验使用：两者都没有时应直接拒绝，而不是等脚本文本里报错。
func HasMySQLTarget(params map[string]string) bool {
	return strings.TrimSpace(params[VarMySQLConn]) != "" || strings.TrimSpace(params[VarDBHost]) != ""
}
