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
		"https://registry.local:5000":     "registry.local:5000",
		"http://registry.local":           "registry.local",
		"registry.local:5000":             "registry.local:5000",
		"registry.local":                  "registry.local",
		"https://harbor.local/harbor/":    "harbor.local",
		"":                                "",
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

// TestConvertReport 报告转换：digest 取 RepoDigests、OS 归一化、重复条目去重、CVSS 取最高分。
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
	      "Vulnerabilities": [
	        {"VulnerabilityID":"CVE-2024-0001","PkgName":"openssl","InstalledVersion":"3.0.11-1",
	         "FixedVersion":"3.0.13-1","Severity":"HIGH","Title":"openssl flaw","PrimaryURL":"https://x/1",
	         "CVSS":{"nvd":{"V3Score":7.5},"redhat":{"V3Score":8.1}}},
	        {"VulnerabilityID":"CVE-2024-0001","PkgName":"libssl3","InstalledVersion":"3.0.11-1",
	         "FixedVersion":"","Severity":"high","Title":"同样的 CVE 另一个包"}
	      ]
	    },
	    {
	      "Target": "nginx (debian 12.5)",
	      "Class": "os-pkgs",
	      "Vulnerabilities": [
	        {"VulnerabilityID":"CVE-2024-0001","PkgName":"openssl","InstalledVersion":"3.0.11-1",
	         "Severity":"CRITICAL","Title":"重复条目应被去掉"}
	      ]
	    }
	  ]
	}`
	var rep trivyReport
	if err := json.Unmarshal([]byte(sample), &rep); err != nil {
		t.Fatalf("样例 JSON 解析失败：%v", err)
	}
	digest, osFamily, osVersion, vulns := convertReport(&rep)
	if digest != "sha256:abcdef0123456789" {
		t.Fatalf("digest = %q（应优先取 RepoDigests）", digest)
	}
	if osFamily != "debian" || osVersion != "12.5" {
		t.Fatalf("OS = %q %q", osFamily, osVersion)
	}
	if len(vulns) != 2 {
		t.Fatalf("漏洞数 = %d，期望 2（同 CVE 同包同版本只留一条）", len(vulns))
	}
	if vulns[0].Severity != "HIGH" {
		t.Fatalf("严重级应归一化为大写，实际 %q", vulns[0].Severity)
	}
	if vulns[0].CVSS != 8.1 {
		t.Fatalf("CVSS 应取各来源最高分，实际 %v", vulns[0].CVSS)
	}
	if vulns[1].Fixed != "" {
		t.Fatal("无修复版本时 Fixed 应为空（前端据它判断「不可修复」）")
	}
	crit, high, _, _, _, fixable := summarize(vulns)
	if crit != 0 || high != 2 || fixable != 1 {
		t.Fatalf("统计 = crit %d high %d fixable %d，期望 0/2/1", crit, high, fixable)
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
