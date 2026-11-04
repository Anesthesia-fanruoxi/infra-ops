package stack

import (
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"infra-ops/model"
)

// TestGenSecret32 生成的口令必须满足「32 位 + 数字/大写/小写/符号各至少一个」，
// 且两次生成不能相同（crypto/rand 失效会表现为固定值，靠这条能立刻发现）。
func TestGenSecret32(t *testing.T) {
	s1, err := genSecret32()
	if err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	if len([]rune(s1)) != secretLen {
		t.Fatalf("长度应为 %d，实际 %d（%s）", secretLen, len([]rune(s1)), s1)
	}
	var hasU, hasL, hasD, hasS bool
	for _, r := range s1 {
		switch {
		case strings.ContainsRune(secretUpper, r):
			hasU = true
		case strings.ContainsRune(secretLower, r):
			hasL = true
		case strings.ContainsRune(secretDigit, r):
			hasD = true
		case strings.ContainsRune(secretSym, r):
			hasS = true
		default:
			t.Fatalf("出现了字符集之外的字符 %q：这个密码会进 SQL / compose / shell，多一个字符就要多一处转义", r)
		}
	}
	if !hasU || !hasL || !hasD || !hasS {
		t.Fatalf("四类字符必须都有：大写=%v 小写=%v 数字=%v 符号=%v（%s）", hasU, hasL, hasD, hasS, s1)
	}

	s2, _ := genSecret32()
	if s1 == s2 {
		t.Fatal("两次生成结果相同：随机源没生效，等于所有集群共用一个口令")
	}
}

// TestFillAutoGenVars 自动填充的边界：只填空值、不覆盖用户填的、哈希必须由明文算得。
func TestFillAutoGenVars(t *testing.T) {
	bp := model.StackBlueprint{SharedVars: []model.StackVar{
		{Name: "console_password", AutoGen: "secret32"},
		{Name: "console_hash", AutoGen: "bcrypt:console_password"},
		{Name: "keep", AutoGen: "secret32"},
		{Name: "manual", AutoGen: "secret32"},
	}}
	params := map[string]string{"keep": "user-provided", "manual": ""}
	fillAutoGenVars(bp, params)

	if params["keep"] != "user-provided" {
		t.Fatalf("用户已经填了值就不能覆盖，实际 %q", params["keep"])
	}
	if len(params["console_password"]) != secretLen {
		t.Fatalf("随机密码未生成: %q", params["console_password"])
	}
	if len(params["manual"]) != secretLen {
		t.Fatalf("空值应被填充: %q", params["manual"])
	}
	// 哈希必须对应同一个明文：否则控制台登录用的是另一个密码
	if err := bcrypt.CompareHashAndPassword([]byte(params["console_hash"]), []byte(params["console_password"])); err != nil {
		t.Fatalf("哈希与明文不匹配（Nacos 控制台会登不上）: %v", err)
	}
}

// TestFillAutoGenVarsSkipsUnknownSource 声明顺序写错（引用一个不存在的变量）时不能产出空哈希，
// 否则 SQL 里会插进一条空密码记录，Nacos 直接起不来。
func TestFillAutoGenVarsSkipsUnknownSource(t *testing.T) {
	bp := model.StackBlueprint{SharedVars: []model.StackVar{
		{Name: "hash_only", AutoGen: "bcrypt:missing_password"},
	}}
	params := map[string]string{}
	fillAutoGenVars(bp, params)
	if params["hash_only"] != "" {
		t.Fatalf("明文缺失时不该生成哈希，实际 %q", params["hash_only"])
	}
}
