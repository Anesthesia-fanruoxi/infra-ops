// settings KV 配置存取与首次启动引导初始化。
package setting

import (
	"database/sql"
	"strings"

	"infra-ops/store"
)

// settings 表键常量。
const (
	SettingSecretKey        = "security.secret_key"
	SettingSSHTimeout       = "ssh.timeout"
	SettingSSHHostKeyPolicy = "ssh.host_key_policy"
	SettingProbeInterval    = "probe.interval"
	SettingProbeConcurrency = "probe.concurrency"
	SettingDeployConc       = "deploy.concurrency"
	SettingLogRetentionDays = "deploy.log_retention_days"
	// 部署脚本执行 SQL 用的 MySQL 客户端镜像：目标机没有 mysql 客户端时，
	// 临时拉起该镜像的容器执行建库/导表/建账号（不落地常驻服务）。
	SettingMySQLClientImage = "deploy.mysql_client_image"
	// 后台自动任务总开关：主机探活、ES 数据视图定时同步、ES 字段缓存探测。
	// 关闭后只保留手动触发（页面上的「刷新 / 立即探测」仍可用），避免在共享环境里
	// 平台自己定时打集群/SSH。值为 "1"/"0"。
	SettingAutoProbe = "system.auto_probe"

	// AI（MySQL 工具的「自然语言生成 SQL」）：内置厂商 + OpenAI 兼容接口三件套 + 超时。
	// 选定内置厂商后接口地址由平台派生，用户只需填密钥；密钥以密文（Base64 包裹）存库，读取时由 crypto.Service 解密。
	SettingAIProvider = "ai.provider"
	SettingAIEnabled  = "ai.enabled"
	SettingAIBaseURL  = "ai.base_url"
	SettingAIModel    = "ai.model"
	SettingAIAPIKey   = "ai.api_key"
	SettingAITimeout  = "ai.timeout"
)

// SettingsRepo settings 表 KV 存取。
type SettingsRepo struct{}

// NewSettingsRepo 创建 settings 存取对象。
func NewSettingsRepo() *SettingsRepo { return &SettingsRepo{} }

// Get 读取单个配置项，不存在返回空串。
func (r *SettingsRepo) Get(key string) (string, error) {
	var v string
	err := store.DB.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

// AutoProbeEnabled 后台自动任务（主机探活 / ES 视图同步 / 字段探测）是否启用。
// 缺省启用：只有明确存了 0/false/off/no 才算关闭。手动触发不受此开关影响。
func (r *SettingsRepo) AutoProbeEnabled() bool {
	v, err := r.Get(SettingAutoProbe)
	if err != nil {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// GetAll 读取全部配置项。
func (r *SettingsRepo) GetAll() (map[string]string, error) {
	rows, err := store.DB.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	m := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		m[k] = v
	}
	return m, rows.Err()
}

// Set 写入单个配置项（upsert）。
func (r *SettingsRepo) Set(key, value string) error {
	_, err := store.DB.Exec(`INSERT INTO settings(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value,
		updated_at=datetime('now','localtime')`, key, value)
	return err
}

// EnsureBootstrap 首次启动写入默认配置；已初始化则跳过。
// 返回是否执行了本次初始化。
func (r *SettingsRepo) EnsureBootstrap(secretKey string) (bool, error) {
	v, err := r.Get(SettingSecretKey)
	if err != nil {
		return false, err
	}
	if v != "" {
		return false, nil
	}
	defaults := [][2]string{
		{SettingSecretKey, secretKey},
		{SettingSSHTimeout, "8"},
		{SettingSSHHostKeyPolicy, "tofu"},
		{SettingProbeInterval, "60"},
		{SettingProbeConcurrency, "auto"},
		{SettingDeployConc, "auto"},
		{SettingLogRetentionDays, "30"},
		{SettingMySQLClientImage, "mysql:8.0"},
		{SettingAutoProbe, "1"},
	}
	for _, kv := range defaults {
		if err := r.Set(kv[0], kv[1]); err != nil {
			return false, err
		}
	}
	return true, nil
}

// EnsureRuntimeDefaults 补齐后续版本新增的运行配置键。
// 仅 INSERT 缺失项，不覆盖已有值；每次启动幂等调用。
func (r *SettingsRepo) EnsureRuntimeDefaults() error {
	defaults := [][2]string{
		{SettingProbeInterval, "60"},
		{SettingProbeConcurrency, "auto"},
		{SettingDeployConc, "auto"},
		{SettingLogRetentionDays, "30"},
		{SettingAIProvider, ""},
		{SettingAIEnabled, "0"},
		{SettingAIBaseURL, ""},
		{SettingAIModel, ""},
		{SettingAITimeout, "90"},
		{SettingMySQLClientImage, "mysql:8.0"},
		{SettingAutoProbe, "1"},
	}
	for _, kv := range defaults {
		if _, err := store.DB.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING`, kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}
