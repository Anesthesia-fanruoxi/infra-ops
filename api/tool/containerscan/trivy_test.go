package containerscan

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"infra-ops/model"
)

// TestRegistryHost registry 地址归一化：裸 host:port 不能被 url.Parse 当成 scheme。
func TestRegistryHost(t *testing.T) {
	cases := map[string]string{
		"https://registry.local:5000":  "registry.local:5000",
		"http://registry.local":        "registry.local",
		"registry.local:5000":          "registry.local:5000",
		"registry.local":               "registry.local",
		"https://harbor.local/harbor/": "harbor.local",
		"":                             "",
	}
	for in, want := range cases {
		if got := registryHost(in); got != want {
			t.Fatalf("registryHost(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestImageRef 镜像引用拼接：补默认 tag、去重斜杠、拒绝空仓库。
func TestImageRef(t *testing.T) {
	reg := &model.Registry{URL: "https://registry.local:5000"}
	got, err := imageRef(reg, "/library/nginx/", "1.25")
	if err != nil || got != "registry.local:5000/library/nginx:1.25" {
		t.Fatalf("imageRef = %q, %v", got, err)
	}
	got, _ = imageRef(reg, "library/nginx", "")
	if got != "registry.local:5000/library/nginx:latest" {
		t.Fatalf("空 tag 应补 latest，实际 %q", got)
	}
	if _, err := imageRef(reg, "  ", "x"); err == nil {
		t.Fatal("空仓库名应当报错")
	}
	if _, err := imageRef(&model.Registry{URL: " "}, "a", "b"); err == nil {
		t.Fatal("空仓库地址应当报错")
	}
}

// TestConvertReport 报告转换：只收语言包、digest 取 RepoDigests、OS 归一化、
// 重复条目去重、CVSS 取最高分、生态与依赖总数按 lang-pkgs 汇总。
func TestConvertReport(t *testing.T) {
	const sample = `{
	  "SchemaVersion": 2,
	  "ArtifactName": "registry.local/lib/nginx:1.25",
	  "Metadata": {
	    "OS": {"Family": "debian", "Name": "12.5"},
	    "RepoDigests": ["registry.local/lib/nginx@sha256:abcdef0123456789"],
	    "ImageID": "sha256:configonly"
	  },
	  "Results": [
	    {
	      "Target": "nginx (debian 12.5)",
	      "Class": "os-pkgs",
	      "Type": "debian",
	      "Vulnerabilities": [
	        {"VulnerabilityID":"CVE-2024-9999","PkgName":"openssl","InstalledVersion":"3.0.11-1",
	         "FixedVersion":"3.0.13-1","Severity":"CRITICAL","Title":"OS 包漏洞不应入库"}
	      ]
	    },
	    {
	      "Target": "go.sum",
	      "Class": "lang-pkgs",
	      "Type": "golang",
	      "Packages": [
	        {"Name":"golang.org/x/net","Version":"v0.10.0"},
	        {"Name":"github.com/gin-gonic/gin","Version":"v1.9.0"}
	      ],
	      "Vulnerabilities": [
	        {"VulnerabilityID":"CVE-2024-0001","PkgName":"golang.org/x/net","InstalledVersion":"v0.10.0",
	         "FixedVersion":"v0.17.0","Severity":"HIGH","Title":"依赖库漏洞","PrimaryURL":"https://x/1",
	         "Description":"A malicious peer can exhaust memory by sending crafted HTTP/2 frames.",
	         "Relationship":"direct","CVSS":{"nvd":{"V3Score":7.5},"redhat":{"V3Score":8.1}}},
	        {"VulnerabilityID":"CVE-2024-0001","PkgName":"golang.org/x/text","InstalledVersion":"v0.9.0",
	         "FixedVersion":"","Severity":"high","Title":"同一个 CVE 另一个包","Relationship":"indirect"}
	      ]
	    },
	    {
	      "Target": "go.sum",
	      "Class": "lang-pkgs",
	      "Type": "golang",
	      "Vulnerabilities": [
	        {"VulnerabilityID":"CVE-2024-0001","PkgName":"golang.org/x/net","InstalledVersion":"v0.10.0",
	         "Severity":"CRITICAL","Title":"重复条目应被去掉"}
	      ]
	    }
	  ]
	}`
	var rep trivyReport
	if err := json.Unmarshal([]byte(sample), &rep); err != nil {
		t.Fatalf("样例 JSON 解析失败：%v", err)
	}
	sum := convertReport(&rep)
	if sum.Digest != "sha256:abcdef0123456789" {
		t.Fatalf("digest = %q（应优先取 RepoDigests）", sum.Digest)
	}
	if sum.OSFamily != "debian" || sum.OSVersion != "12.5" {
		t.Fatalf("OS = %q %q", sum.OSFamily, sum.OSVersion)
	}
	if len(sum.Vulns) != 2 {
		t.Fatalf("漏洞数 = %d，期望 2（OS 包丢弃 + 同 CVE 同包同版本去重）", len(sum.Vulns))
	}
	for _, v := range sum.Vulns {
		if v.PkgName == "openssl" {
			t.Fatal("OS 包漏洞不该出现在结果里：服务只暴露自己的依赖，OS 包结论会把真正要修的库埋掉")
		}
		if v.Ecosystem != "golang" {
			t.Fatalf("生态 = %q，期望 golang", v.Ecosystem)
		}
	}
	if sum.Vulns[0].Severity != "HIGH" {
		t.Fatalf("严重级应归一化为大写，实际 %q", sum.Vulns[0].Severity)
	}
	if sum.Vulns[0].CVSS != 8.1 {
		t.Fatalf("CVSS 应取各来源最高分，实际 %v", sum.Vulns[0].CVSS)
	}
	if sum.Vulns[0].Relationship != "direct" || sum.Vulns[1].Relationship != "indirect" {
		t.Fatalf("依赖关系未保留：%q / %q", sum.Vulns[0].Relationship, sum.Vulns[1].Relationship)
	}
	if !strings.Contains(sum.Vulns[0].Description, "crafted HTTP/2 frames") {
		t.Fatal("公告原文未落库：AI 逐条解释成因就没有依据")
	}
	if sum.Vulns[1].Fixed != "" {
		t.Fatal("无修复版本时 Fixed 应为空（前端据它判断「不可修复」）")
	}
	if sum.PkgCount != 2 {
		t.Fatalf("依赖总数 = %d，期望 2（按 Packages 唯一 name@version 统计）", sum.PkgCount)
	}
	if len(sum.Ecosystems) != 1 || sum.Ecosystems[0] != "golang" {
		t.Fatalf("生态列表 = %v，期望 [golang]", sum.Ecosystems)
	}

	crit, high, _, _, _, fixable := summarize(sum.Vulns)
	if crit != 0 || high != 2 || fixable != 1 {
		t.Fatalf("统计 = crit %d high %d fixable %d，期望 0/2/1", crit, high, fixable)
	}
}

// TestEcosystemOf 生态归一：trivy 的 Target Type 五花八门（pom/jar/gradle 都是 JVM），
// 展示层要收敛成语言级别，否则筛选下拉里会出现十几项同义项。
func TestEcosystemOf(t *testing.T) {
	cases := map[string]string{
		"golang": "golang", "GoBinary": "golang", "npm": "npm", "yarn": "npm",
		"pom": "maven", "jar": "maven", "gradle": "maven",
		"pip": "pypi", "poetry": "pypi", "cargo": "rust", "composer": "php",
		"nuget": "nuget", "gem": "ruby", "": "", "custom-thing": "custom-thing",
	}
	for in, want := range cases {
		if got := ecosystemOf(in); got != want {
			t.Fatalf("ecosystemOf(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestNormalizeSeverity 未知严重级一律 UNKNOWN，避免前端配色表出现空洞。
func TestNormalizeSeverity(t *testing.T) {
	cases := map[string]string{
		"critical": "CRITICAL", "High": "HIGH", " medium ": "MEDIUM",
		"low": "LOW", "": "UNKNOWN", "negligible": "UNKNOWN",
	}
	for in, want := range cases {
		if got := normalizeSeverity(in); got != want {
			t.Fatalf("normalizeSeverity(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestTruncRunes 标题按字符（不是字节）截断，中文标题不能截出半个字。
func TestTruncRunes(t *testing.T) {
	if got := truncRunes("中文标题", 2); got != "中文…" {
		t.Fatalf("截断结果 = %q", got)
	}
	if got := truncRunes("short", 10); got != "short" {
		t.Fatalf("不应截断，实际 %q", got)
	}
}

// TestTrivyDBRepos 库源必须显式给出，且**不能**包含 mirror.gcr.io：
// 那是 trivy 的内置首源，国内直连超时后 trivy 不会自动换源，直接把 FATAL 抛出来。
func TestTrivyDBRepos(t *testing.T) {
	os.Unsetenv("INFRA_OPS_TRIVY_DB_REPO")
	got := trivyDBRepos()
	if len(got) != 2 || got[0] != trivyDBRepoECR || got[1] != trivyDBRepoGHCR {
		t.Fatalf("默认库源 = %v，期望 [%s %s]", got, trivyDBRepoECR, trivyDBRepoGHCR)
	}
	for _, r := range got {
		if strings.Contains(r, "mirror.gcr.io") {
			t.Fatalf("库源不应包含 mirror.gcr.io：%v", got)
		}
	}

	t.Setenv("INFRA_OPS_TRIVY_DB_REPO", " my.registry/db:2 , other/db:2 ")
	got = trivyDBRepos()
	if len(got) != 2 || got[0] != "my.registry/db:2" || got[1] != "other/db:2" {
		t.Fatalf("环境变量覆盖后 = %v", got)
	}

	t.Setenv("INFRA_OPS_TRIVY_JAVA_DB_REPO", "java/db:1")
	if j := trivyJavaDBRepos(); len(j) != 1 || j[0] != "java/db:1" {
		t.Fatalf("java 库源覆盖后 = %v", j)
	}
}

// TestFriendlyTrivyError 原始 OCI 报错要翻译成「哪一步失败」，而不是把 dial tcp 原文甩给用户。
func TestFriendlyTrivyError(t *testing.T) {
	slow := "FATAL Fatal error run error: init error: DB error: failed to download vulnerability DB: " +
		"OCI artifact error: context deadline exceeded"
	if msg := friendlyTrivyError(slow, nil); !strings.Contains(msg, "漏洞库下载超时") {
		t.Fatalf("超时未翻译：%s", msg)
	}
	auth := "unauthorized: authentication required"
	if msg := friendlyTrivyError(auth, nil); !strings.Contains(msg, "认证失败") {
		t.Fatalf("认证错误未翻译：%s", msg)
	}
	if msg := friendlyTrivyError("", io.ErrUnexpectedEOF); !strings.Contains(msg, "扫描失败") {
		t.Fatalf("空 stderr 应回落到扫描失败：%s", msg)
	}
}
