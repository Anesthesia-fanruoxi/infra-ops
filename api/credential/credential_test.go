package credential

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// genOpenSSHKey 生成一把 OpenSSH 格式的 ed25519 私钥（与 ssh-keygen 默认产出同形）。
func genOpenSSHKey(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "test@infra-ops")
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(block))
}

// TestValidatePrivateKeyOK 有效私钥：返回 OpenSSH 指纹，且对尾部空白不敏感
// （从文件读上来常带换行，不能因为多一个 \n 就判失败）。
func TestValidatePrivateKeyOK(t *testing.T) {
	key := genOpenSSHKey(t)
	for _, in := range []string{key, key + "\n\n", "  " + key + "  "} {
		fp, err := validatePrivateKey(in)
		if err != nil {
			t.Fatalf("有效私钥被判无效：%v", err)
		}
		if !strings.HasPrefix(fp, "SHA256:") {
			t.Fatalf("指纹格式 = %q，期望 SHA256:… 形式", fp)
		}
	}
}

// TestValidatePrivateKeyPEM 传统 PEM（BEGIN RSA PRIVATE KEY）也要能认。
func TestValidatePrivateKeyPEM(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)}
	key := string(pem.EncodeToMemory(block))

	fp, err := validatePrivateKey(key)
	if err != nil {
		t.Fatalf("PEM 私钥被判无效：%v", err)
	}
	if !strings.HasPrefix(fp, "SHA256:") {
		t.Fatalf("指纹格式 = %q", fp)
	}
}

// TestValidatePrivateKeyPassphrase 带口令的私钥要给出可操作的提示，而不是笼统的「格式错误」。
func TestValidatePrivateKeyPassphrase(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "test", []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = validatePrivateKey(string(pem.EncodeToMemory(block)))
	if err == nil {
		t.Fatal("加密私钥不应通过校验")
	}
	if !strings.Contains(err.Error(), "passphrase") {
		t.Fatalf("错误信息应说明是口令问题，实际：%v", err)
	}
}

// TestValidatePrivateKeyGarbage 垃圾内容必须挡在入库前。
func TestValidatePrivateKeyGarbage(t *testing.T) {
	for _, in := range []string{"", "root", "-----BEGIN OPENSSH PRIVATE KEY-----\nnotbase64\n-----END OPENSSH PRIVATE KEY-----"} {
		if _, err := validatePrivateKey(in); err == nil {
			t.Fatalf("%q 不应通过校验", in)
		}
	}
}

// TestGenerateSSHKey 自动生成必须产出「同一条链路能直接用」的密钥：
// 私钥过 validatePrivateKey、公钥行能被解析，且两者指纹一致。
func TestGenerateSSHKey(t *testing.T) {
	priv, pub, fp, err := generateSSHKey(2048)
	if err != nil {
		t.Fatal(err)
	}
	gotFP, err := validatePrivateKey(priv)
	if err != nil {
		t.Fatalf("生成的私钥未通过校验：%v", err)
	}
	if gotFP != fp {
		t.Fatalf("指纹不一致：私钥 %q / 公钥 %q", gotFP, fp)
	}
	if !strings.HasPrefix(pub, "ssh-rsa ") {
		t.Fatalf("公钥不是 ssh-rsa 行：%q", pub)
	}
	pubKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pub))
	if err != nil {
		t.Fatalf("公钥行无法解析：%v", err)
	}
	if ssh.FingerprintSHA256(pubKey) != fp {
		t.Fatalf("公钥指纹与返回值不一致：%q", ssh.FingerprintSHA256(pubKey))
	}
}

// TestSecretLabel 报错文案按类型走，别把「私钥」写成「密码」。
func TestSecretLabel(t *testing.T) {
	if secretLabel("private_key") != "私钥" || secretLabel("password") != "密码" {
		t.Fatalf("secretLabel 文案不对：%q / %q", secretLabel("private_key"), secretLabel("password"))
	}
}
