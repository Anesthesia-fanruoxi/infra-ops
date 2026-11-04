package nacos

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// TestClientAuthAndConfigs 鉴权与请求路径：配置了账号时先登录，后续请求带 accessToken；
// 控制台地址里的 /nacos 被剥离，请求侧只拼一次。
func TestClientAuthAndConfigs(t *testing.T) {
	var gotToken string
	loginCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/nacos/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		loginCalls++
		_ = r.ParseForm()
		if r.Form.Get("username") != "nacos" || r.Form.Get("password") != "secret" {
			http.Error(w, "bad credentials", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"accessToken":"tok-123","tokenTtl":18000,"globalAdmin":true}`))
	})
	mux.HandleFunc("/nacos/v1/cs/configs", func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.URL.Query().Get("accessToken")
		_, _ = w.Write([]byte(`{"totalCount":1,"pageItems":[{"id":"1","dataId":"order.yaml","group":"DEFAULT_GROUP","type":"yaml","md5":"abc"}]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 模拟用户粘贴的是控制台地址（带 /nacos）
	cl, err := newClient(srv.URL+"/nacos", "nacos", []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		TotalCount int64 `json:"totalCount"`
		PageItems  []struct {
			DataID string `json:"dataId"`
			Type   string `json:"type"`
		} `json:"pageItems"`
	}
	if err := cl.getJSON(context.Background(), "/nacos/v1/cs/configs", url.Values{"search": {"blur"}}, &raw); err != nil {
		t.Fatalf("读取配置列表失败: %v", err)
	}
	if loginCalls != 1 {
		t.Fatalf("应登录一次，实际 %d", loginCalls)
	}
	if gotToken != "tok-123" {
		t.Fatalf("请求未带 accessToken: %q", gotToken)
	}
	if raw.TotalCount != 1 || len(raw.PageItems) != 1 || raw.PageItems[0].DataID != "order.yaml" {
		t.Fatalf("列表解析异常: %+v", raw)
	}
	// token 有缓存：第二次请求不再登录
	if err := cl.getJSON(context.Background(), "/nacos/v1/cs/configs", url.Values{}, &raw); err != nil {
		t.Fatal(err)
	}
	if loginCalls != 1 {
		t.Fatalf("token 应复用，登录次数=%d", loginCalls)
	}
}

// TestClientAnonymous 未配置账号时不登录，直接匿名请求（未开鉴权的实例）。
func TestClientAnonymous(t *testing.T) {
	loginCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/nacos/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		loginCalls++
		http.NotFound(w, r)
	})
	mux.HandleFunc("/nacos/v1/console/health/readiness", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cl, err := newClient(srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.do(context.Background(), http.MethodGet, "/nacos/v1/console/health/readiness", nil, nil); err != nil {
		t.Fatal(err)
	}
	if loginCalls != 0 {
		t.Fatal("匿名连接不应尝试登录")
	}
}

// TestNormalizeBase 接入地址规范化：补 scheme、去掉控制台地址尾部的 /nacos。
// 使用者多数直接粘贴控制台地址（http://ip:8848/nacos），不收敛就会变成 /nacos/nacos/v1/...
func TestNormalizeBase(t *testing.T) {
	cases := []struct{ in, want string }{
		{"192.168.6.42:8848", "http://192.168.6.42:8848"},
		{"http://192.168.6.42:8848", "http://192.168.6.42:8848"},
		{"http://192.168.6.42:8848/nacos", "http://192.168.6.42:8848"},
		{"http://192.168.6.42:8848/nacos/", "http://192.168.6.42:8848"},
		{"https://nacos.example.com", "https://nacos.example.com"},
		{"https://gw/nacos-prod", "https://gw/nacos-prod"},
	}
	for _, c := range cases {
		got, err := normalizeBase(c.in)
		if err != nil {
			t.Fatalf("%s 应合法: %v", c.in, err)
		}
		if got != c.want {
			t.Fatalf("%s -> %s，期望 %s", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"", "ftp://host", "http://"} {
		if _, err := normalizeBase(bad); err == nil {
			t.Fatalf("%q 应被拒绝", bad)
		}
	}
}

// TestParseNamespaces 命名空间解析：Nacos 的展示名字段是 namespaceShowName（驼峰），
// 之前按 namespace_show_name 解析，名字整片丢失，前端只能显示 UUID。
func TestParseNamespaces(t *testing.T) {
	body := []byte(`{"code":200,"message":null,"data":[
		{"namespace":"","namespaceShowName":"public","namespaceDesc":null,"quota":200,"configCount":3,"type":0},
		{"namespace":"e3c26b59-c57f-4d1a-b128-d7afcf1cef93","namespaceShowName":"生产环境","configCount":12,"type":2}
	]}`)
	list, err := parseNamespaces(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("应解析出 2 个命名空间，实际 %d", len(list))
	}
	if list[0].ID != "" || list[0].ShowName != "public" {
		t.Fatalf("public 命名空间解析异常: %+v", list[0])
	}
	if list[1].ShowName != "生产环境" || list[1].ConfigCount != 12 {
		t.Fatalf("展示名 / 配置数解析异常: %+v", list[1])
	}

	// 1.x 老形态：顶层 namespace 数组
	old := []byte(`{"namespace":[{"namespace":"dev","namespaceShowName":"开发","configCount":1}]}`)
	list, err = parseNamespaces(old)
	if err != nil {
		t.Fatalf("1.x 形态应可解析: %v", err)
	}
	if len(list) != 1 || list[0].ShowName != "开发" {
		t.Fatalf("1.x 形态解析异常: %+v", list)
	}
}

// TestConfigQueryUsesTenant 检索参数：命名空间必须走 tenant（v1），
// 传 namespaceId 会被服务端忽略，导致任何命名空间都只能查到 public 的配置。
func TestConfigQueryUsesTenant(t *testing.T) {
	q := configQuery("e3c26b59-c57f-4d1a-b128-d7afcf1cef93", 2, 50, "*order*", "*")
	if got := q.Get("tenant"); got != "e3c26b59-c57f-4d1a-b128-d7afcf1cef93" {
		t.Fatalf("tenant 参数缺失或错误: %q", got)
	}
	if q.Has("namespaceId") {
		t.Fatal("v1 配置接口应使用 tenant，不应再传 namespaceId")
	}
	if q.Get("search") != "blur" || q.Get("pageNo") != "2" || q.Get("pageSize") != "50" ||
		q.Get("dataId") != "*order*" || q.Get("group") != "*" {
		t.Fatalf("检索参数异常: %v", q)
	}
}

// TestParseConfigDetail 配置详情解析：show=all 回的是驼峰字段（dataId / appName），
// 之前按 data_id 解不出来，整份响应被当成正文塞进界面（一坨转义 JSON）。
func TestParseConfigDetail(t *testing.T) {
	body := []byte(`{"id":"467","dataId":"jieyihua-request.yaml","group":"DEFAULT_GROUP",
		"content":"server:\n  port: 8080\n","md5":"1f45872b81000","tenant":"e3c2","appName":"mall","type":"yaml"}`)
	d := parseConfigDetail(body, "jw", "G", "ns")
	if d.DataID != "jieyihua-request.yaml" || d.Group != "DEFAULT_GROUP" {
		t.Fatalf("dataId / group 解析异常: %+v", d)
	}
	if d.Content != "server:\n  port: 8080\n" {
		t.Fatalf("正文不应是接口响应本身: %q", d.Content)
	}
	if d.MD5 != "1f45872b81000" || d.Type != "yaml" || d.AppName != "mall" || d.Tenant != "e3c2" {
		t.Fatalf("元信息解析异常: %+v", d)
	}

	// 老版本不认 show=all，直接回纯文本：正文就是 body
	d = parseConfigDetail([]byte("a=1\nb=2\n"), "a.properties", "DEFAULT_GROUP", "dev")
	if d.DataID != "a.properties" || d.Group != "DEFAULT_GROUP" || d.Tenant != "dev" {
		t.Fatalf("纯文本兜底定位异常: %+v", d)
	}
	if d.Content != "a=1\nb=2\n" {
		t.Fatalf("纯文本兜底正文异常: %q", d.Content)
	}
}

// TestFetchConfigPageMD5Fallback Nacos 2.3.2 实测检索接口的 pageItems.md5 是 null，
// 但同一条响应里带着完整正文。必须用正文本地算出 md5，否则合并空间会把所有条目
// 误判成「一致」，引进来才发现两侧内容不同。服务端给了 md5 时保持原值。
func TestFetchConfigPageMD5Fallback(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/nacos/v1/cs/configs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"totalCount":2,"pageItems":[
			{"dataId":"a.yaml","group":"DEFAULT_GROUP","md5":null,"content":"k: v\n","type":"yaml"},
			{"dataId":"b.yaml","group":"DEFAULT_GROUP","md5":"keep-me","content":"x: 1\n","type":"yaml"}]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cl, err := newClient(srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	items, total, err := fetchConfigPage(context.Background(), cl, "ns", 1, 200, "*", "*")
	if err != nil {
		t.Fatalf("读取配置列表失败: %v", err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("列表解析异常: total=%d len=%d", total, len(items))
	}
	if want := md5Hex("k: v\n"); items[0].MD5 != want {
		t.Fatalf("md5 为空时应按正文补算：期望 %s，实际 %q", want, items[0].MD5)
	}
	if items[1].MD5 != "keep-me" {
		t.Fatalf("服务端已给 md5 时不应覆盖，实际 %q", items[1].MD5)
	}
	if items[0].Content != "k: v\n" {
		t.Fatalf("正文应保留在后端结构里，实际 %q", items[0].Content)
	}
}

// TestFuzzy 配置检索表达式：空输入用 * 表示不过滤，普通关键字自动包 *。
func TestFuzzy(t *testing.T) {
	cases := map[string]string{
		"":         "*",
		"   ":      "*",
		"order":    "*order*",
		"*order*":  "*order*",
		" DATA_* ": "DATA_*",
	}
	for in, want := range cases {
		if got := fuzzy(in); got != want {
			t.Fatalf("fuzzy(%q) = %q，期望 %q", in, got, want)
		}
	}
}
