package credential

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"infra-ops/common/crypto"
	"infra-ops/model"
	"infra-ops/store"
	"infra-ops/store/repo"
)

// revealEnv 统一响应信封：Data 是 interface{}，按用例解成具体类型。
type revealEnv struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type revealFixture struct {
	router *gin.Engine
	cred   *repo.CredentialRepo
	audit  *repo.AuditRepo
	crypt  *crypto.Service
}

// setupReveal 每个用例一份独立临时库与独立主密钥：store.DB 是包级全局，用例之间不能互相污染。
func setupReveal(t *testing.T) *revealFixture {
	t.Helper()
	if err := store.Open(filepath.Join(t.TempDir(), "credential-reveal.db")); err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	t.Cleanup(store.Close)

	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("生成主密钥失败: %v", err)
	}
	svc, err := crypto.NewService(key)
	if err != nil {
		t.Fatalf("初始化加密服务失败: %v", err)
	}

	credRepo := repo.NewCredentialRepo()
	auditRepo := repo.NewAuditRepo()
	h := NewHandler(credRepo, svc, nil, auditRepo)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/credentials/:id/secret", h.Reveal)

	return &revealFixture{router: r, cred: credRepo, audit: auditRepo, crypt: svc}
}

// seedCredential 直接落一条已加密凭据，返回其 ID。
func (f *revealFixture) seedCredential(t *testing.T, name, typ, username, plain string) int64 {
	t.Helper()
	enc, err := f.crypt.Encrypt([]byte(plain))
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	id, err := f.cred.Create(&model.Credential{
		Name: name, Type: typ, Username: username, EncryptedSecret: enc,
	})
	if err != nil {
		t.Fatalf("写入凭据失败: %v", err)
	}
	return id
}

func (f *revealFixture) get(t *testing.T, path string) (*httptest.ResponseRecorder, revealEnv) {
	t.Helper()
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	var e revealEnv
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("响应不是统一 JSON 结构: %v (body=%q)", err, w.Body.String())
	}
	return w, e
}

// TestRevealReturnsPlaintext 忘记密码时能拿回原文，且类型/用户名一并带出（前端按类型选展示控件）。
func TestRevealReturnsPlaintext(t *testing.T) {
	f := setupReveal(t)
	id := f.seedCredential(t, "生产 root", "password", "root", "p@ss  w0rd")

	w, e := f.get(t, "/api/credentials/"+strconv.FormatInt(id, 10)+"/secret")
	if w.Code != http.StatusOK || e.Code != 0 {
		t.Fatalf("查看明文失败: http=%d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Type     string `json:"type"`
		Username string `json:"username"`
		Secret   string `json:"secret"`
	}
	if err := json.Unmarshal(e.Data, &got); err != nil {
		t.Fatalf("解析 data 失败: %v", err)
	}
	// 密码首尾/中间的空格都是密码的一部分，解密必须原样返回
	if got.Secret != "p@ss  w0rd" {
		t.Fatalf("明文不一致: %q", got.Secret)
	}
	if got.Type != "password" || got.Username != "root" || got.Name != "生产 root" {
		t.Fatalf("元信息不一致: %+v", got)
	}
}

// TestRevealAudits 查看明文必须留痕，且审计内容里不能出现明文本身。
func TestRevealAudits(t *testing.T) {
	f := setupReveal(t)
	id := f.seedCredential(t, "跳板机", "password", "ops", "TopSecret123")

	if _, e := f.get(t, "/api/credentials/"+strconv.FormatInt(id, 10)+"/secret"); e.Code != 0 {
		t.Fatalf("查看明文失败: %+v", e)
	}

	logs, err := f.audit.Recent(10)
	if err != nil {
		t.Fatalf("查询审计失败: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("应写入 1 条审计，实际 %d 条", len(logs))
	}
	got := logs[0]
	if got.Action != "GET /credentials/:id/secret" || got.TargetType != "credentials" || got.TargetID != id {
		t.Fatalf("审计字段不正确: %+v", got)
	}
	if !strings.Contains(got.Message, "跳板机") {
		t.Fatalf("审计消息应能定位到具体凭据: %q", got.Message)
	}
	if strings.Contains(got.Message, "TopSecret123") {
		t.Fatalf("审计里不能落明文: %q", got.Message)
	}
}

// TestRevealMissing 不存在的凭据返回业务错误（前端按 code 提示），不能拖成 500。
func TestRevealMissing(t *testing.T) {
	f := setupReveal(t)
	w, e := f.get(t, "/api/credentials/999/secret")
	if w.Code != http.StatusOK || e.Code == 0 {
		t.Fatalf("不存在凭据应返回业务错误: http=%d body=%s", w.Code, w.Body.String())
	}
}
