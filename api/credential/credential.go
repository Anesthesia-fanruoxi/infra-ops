package credential

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/ssh"

	"infra-ops/api/shared"
	"infra-ops/common/crypto"
	"infra-ops/common/eventbus"
	"infra-ops/common/resp"
	"infra-ops/model"
	"infra-ops/store/repo"
)

type Handler struct {
	repo    *repo.CredentialRepo
	cryptoS *crypto.Service
	bus     *eventbus.Bus
}

func NewHandler(repo *repo.CredentialRepo, cs *crypto.Service, bus *eventbus.Bus) *Handler {
	return &Handler{repo: repo, cryptoS: cs, bus: bus}
}

type createReq struct {
	Name     string `json:"name" binding:"required"`
	Type     string `json:"type" binding:"required,oneof=private_key password"`
	Username string `json:"username"`
	Secret   string `json:"secret" binding:"required"`
	Remark   string `json:"remark"`
}

type updateReq struct {
	Name     string `json:"name" binding:"required"`
	Type     string `json:"type" binding:"required,oneof=private_key password"`
	Username string `json:"username"`
	Secret   string `json:"secret"`
	Remark   string `json:"remark"`
}

// List GET /api/credentials
func (h *Handler) List(c *gin.Context) {
	keyword := c.Query("keyword")
	page, pageSize := shared.ParsePage(c)

	items, total, err := h.repo.List(keyword, page, pageSize)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "查询凭据失败")
		return
	}

	// 列表不返回密文
	type credView struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Type        string `json:"type"`
		Username    string `json:"username"`
		Fingerprint string `json:"fingerprint"`
		Remark      string `json:"remark"`
		CreatedAt   string `json:"created_at"`
		UpdatedAt   string `json:"updated_at"`
	}
	list := make([]credView, len(items))
	for i, item := range items {
		list[i] = credView{
			ID: item.ID, Name: item.Name, Type: item.Type,
			Username: item.Username, Fingerprint: item.Fingerprint,
			Remark: item.Remark, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt,
		}
	}

	resp.OK(c, resp.PageData{List: list, Total: total, Page: page, PageSize: pageSize})
}

// Create POST /api/credentials
func (h *Handler) Create(c *gin.Context) {
	var req createReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	if req.Username == "" {
		req.Username = "root"
	}

	// 私钥先解析再入库：格式不对的钥匙要到连主机时才炸，用户根本不知道是哪把坏了。
	// 只对私钥做 TrimSpace —— 密码首尾的空格是密码的一部分，不能替用户「整理」。
	secret := req.Secret
	if req.Type == "private_key" {
		secret = strings.TrimSpace(secret)
	}
	if secret == "" {
		resp.Fail(c, resp.CodeBadRequest, "请填写或上传凭据内容")
		return
	}
	fingerprint := ""
	if req.Type == "private_key" {
		fp, err := validatePrivateKey(secret)
		if err != nil {
			resp.Fail(c, resp.CodeBadRequest, err.Error())
			return
		}
		fingerprint = fp
	}

	encrypted, err := h.cryptoS.Encrypt([]byte(secret))
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "加密失败")
		return
	}

	cred := &model.Credential{
		Name:            req.Name,
		Type:            req.Type,
		Username:        req.Username,
		EncryptedSecret: encrypted,
		Fingerprint:     fingerprint,
		Remark:          req.Remark,
	}

	id, err := h.repo.Create(cred)
	if err != nil {
		if shared.IsDuplicateErr(err) {
			resp.Fail(c, resp.CodeConflict, "凭据名称已存在")
			return
		}
		resp.ErrHTTP(c, 500, resp.CodeInternal, "创建凭据失败")
		return
	}

	if h.bus != nil {
		h.bus.Publish(eventbus.TopicCredentialChanged, map[string]interface{}{"id": id, "action": "create"})
	}
	resp.OK(c, gin.H{"id": id})
}

// GenerateKey GET /api/credentials/generate-key
//
// 只生成密钥对返回给前端填入表单，不落库；用户点「保存」后仍走 Create 的加密存储。
// 用 GET 是因为它没有任何写副作用，不必在审计里留下一条「写操作」。
func (h *Handler) GenerateKey(c *gin.Context) {
	privateKey, publicKey, fingerprint, err := generateSSHKey(generatedKeyBits)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "生成 SSH 密钥失败")
		return
	}
	resp.OK(c, gin.H{
		"type":        "ssh-rsa",
		"bits":        generatedKeyBits,
		"private_key": privateKey,
		"public_key":  publicKey,
		"fingerprint": fingerprint,
	})
}

// generatedKeyBits 生成密钥的位数。4096 位是运维场景里 RSA 的常用安全规格，
// 老主机也普遍支持；再高只会让生成更慢、认证握手更重。
const generatedKeyBits = 4096

// generateSSHKey 生成一把 RSA 私钥（传统 PEM）及其 OpenSSH 公钥。
//
// 私钥刻意用 PKCS#1 PEM（BEGIN RSA PRIVATE KEY）而不是 OPENSSH 私有格式：
// 前者从 CentOS 6 时代的老 sshd 到新版都能读，后者要 OpenSSH 6.5+ 才支持。
func generateSSHKey(bits int) (privateKey, publicKey, fingerprint string, err error) {
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		return "", "", "", err
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	privateKey = string(pem.EncodeToMemory(block))

	pub, err := ssh.NewPublicKey(&key.PublicKey)
	if err != nil {
		return "", "", "", err
	}
	// authorized_keys 行末尾带注释，方便在目标主机上认出这把钥匙从哪来。
	publicKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " infra-ops"
	fingerprint = ssh.FingerprintSHA256(pub)
	return privateKey, publicKey, fingerprint, nil
}

// Update PUT /api/credentials/{id}
func (h *Handler) Update(c *gin.Context) {
	id := shared.ParseID(c)
	if id == 0 {
		resp.Fail(c, resp.CodeBadRequest, "无效的凭据 ID")
		return
	}

	existing, err := h.repo.GetByID(id)
	if err != nil || existing == nil {
		resp.Fail(c, resp.CodeNotFound, "凭据不存在")
		return
	}

	var req updateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	if req.Username == "" {
		req.Username = existing.Username
	}

	var encrypted []byte
	fingerprint := existing.Fingerprint
	// 同 Create：只 trim 私钥，密码原样保存
	secret := req.Secret
	if req.Type == "private_key" {
		secret = strings.TrimSpace(secret)
	}
	// 类型变了却没给新内容：旧密文是新类型的错误材料（私钥当密码用 / 反之），必须重填
	if secret == "" && req.Type != existing.Type {
		resp.Fail(c, resp.CodeBadRequest, "切换凭据类型时必须重新填写或上传对应的"+secretLabel(req.Type))
		return
	}
	if secret != "" {
		if req.Type == "private_key" {
			fp, err := validatePrivateKey(secret)
			if err != nil {
				resp.Fail(c, resp.CodeBadRequest, err.Error())
				return
			}
			fingerprint = fp
		} else {
			fingerprint = "" // 改成密码类型后旧私钥指纹必须清掉，否则列表会显示一把已经不存在的钥匙
		}
		encrypted, err = h.cryptoS.Encrypt([]byte(secret))
		if err != nil {
			resp.ErrHTTP(c, 500, resp.CodeInternal, "加密失败")
			return
		}
	}

	if err := h.repo.Update(id, req.Name, req.Username, req.Remark, fingerprint, encrypted); err != nil {
		if shared.IsDuplicateErr(err) {
			resp.Fail(c, resp.CodeConflict, "凭据名称已存在")
			return
		}
		resp.ErrHTTP(c, 500, resp.CodeInternal, "更新凭据失败")
		return
	}

	if h.bus != nil {
		h.bus.Publish(eventbus.TopicCredentialChanged, map[string]interface{}{"id": id, "action": "update"})
	}
	resp.OK(c, nil)
}

// Delete DELETE /api/credentials/{id}
func (h *Handler) Delete(c *gin.Context) {
	id := shared.ParseID(c)
	if id == 0 {
		resp.Fail(c, resp.CodeBadRequest, "无效的凭据 ID")
		return
	}

	count, err := h.repo.CountByCredentialID(id)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "查询引用失败")
		return
	}
	if count > 0 {
		resp.Fail(c, resp.CodeConflict, "该凭据正被 "+strconv.Itoa(count)+" 台主机使用")
		return
	}

	if err := h.repo.Delete(id); err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "删除凭据失败")
		return
	}

	resp.OK(c, nil)
}

// validatePrivateKey 校验私钥能否被解析，并返回 OpenSSH 指纹（SHA256:…）。
//
// 指纹用官方格式而不是「整段文本的 sha256」：运维在 `ssh-keygen -lf` 上看到的就是
// SHA256:…，两边能直接对照；而整段文本的哈希会因为多一个换行、多一行注释就完全不同。
func validatePrivateKey(secret string) (string, error) {
	signer, err := ssh.ParsePrivateKey([]byte(strings.TrimSpace(secret) + "\n"))
	if err != nil {
		var passphrase *ssh.PassphraseMissingError
		if errors.As(err, &passphrase) {
			return "", fmt.Errorf("这是带口令（passphrase）的加密私钥，当前只支持免密私钥；" +
				"可用 ssh-keygen -p -f <私钥文件> 去掉口令后再上传")
		}
		return "", fmt.Errorf("不是有效的 SSH 私钥（支持 OpenSSH / RSA / ECDSA / Ed25519 格式）")
	}
	return ssh.FingerprintSHA256(signer.PublicKey()), nil
}

// secretLabel 类型对应的材料名称，用于报错文案。
func secretLabel(typ string) string {
	if typ == "private_key" {
		return "私钥"
	}
	return "密码"
}
