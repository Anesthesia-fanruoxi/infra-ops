package model

// Credential SSH 凭据。
type Credential struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Type            string `json:"type"`
	Username        string `json:"username"`
	EncryptedSecret []byte `json:"-"`
	Fingerprint     string `json:"fingerprint"`
	Remark          string `json:"remark"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

// CredentialKeyFile 桌面端「上传私钥」选中并读回的本地文件。
//
// 内容只在内存里转一手就填进表单，平台不落盘、不留副本：
// 私钥最终仍然走「加密后存库」这一条路，上传只是省掉手工粘贴。
type CredentialKeyFile struct {
	Path     string `json:"path"`
	FileName string `json:"file_name"`
	Content  string `json:"content"`
	Size     int64  `json:"size"`
}

