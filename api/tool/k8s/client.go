package k8s

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type apiStatus int

func (s apiStatus) Error() string {
	return fmt.Sprintf("集群返回 HTTP %d %s", s, http.StatusText(int(s)))
}

type connection struct {
	Server, Token, CA, Cert, Key string
}

func parse(raw string) (connection, error) {
	var cfg struct {
		Current  string `yaml:"current-context"`
		Contexts []struct {
			Name    string
			Context struct{ Cluster, User string }
		}
		Clusters []struct {
			Name    string
			Cluster struct {
				Server string
				CA     string `yaml:"certificate-authority-data"`
				File   string `yaml:"certificate-authority"`
				Skip   bool   `yaml:"insecure-skip-tls-verify"`
			}
		}
		Users []struct {
			Name string
			User struct {
				Token string
				Cert  string `yaml:"client-certificate-data"`
				Key   string `yaml:"client-key-data"`
			}
		}
	}
	var v connection
	if len(raw) > 2<<20 || yaml.Unmarshal([]byte(raw), &cfg) != nil {
		return v, errors.New("请提供有效的 kubeconfig（最大 2 MB）")
	}
	for _, x := range cfg.Contexts {
		if x.Name == "" || x.Name != cfg.Current {
			continue
		}
		for _, s := range cfg.Clusters {
			if s.Name == x.Context.Cluster {
				if s.Cluster.Skip || s.Cluster.File != "" {
					return v, errors.New("需启用 TLS 校验并内嵌 CA 或使用系统信任的证书")
				}
				v.Server = strings.TrimRight(s.Cluster.Server, "/")
				v.CA = s.Cluster.CA
			}
		}
		for _, u := range cfg.Users {
			if u.Name == x.Context.User {
				v.Token = u.User.Token
				v.Cert = u.User.Cert
				v.Key = u.User.Key
			}
		}
		if v.Token == "" && v.Cert == "" {
			return v, errors.New("仅支持内嵌 token 或客户端证书，不执行外部认证插件")
		}
		return v, nil
	}
	return v, errors.New("找不到 current-context")
}

func (v connection) request(ctx context.Context, path, body string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	stream, err := v.open(ctx, path, body)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	const max = 32 << 20
	data, e := io.ReadAll(io.LimitReader(stream, max+1))
	if len(data) > max {
		return nil, errors.New("响应超过 32 MB，请缩小命名空间范围")
	}
	return data, e
}

func (v connection) open(ctx context.Context, path, body string) (io.ReadCloser, error) {
	method := "GET"
	if body != "" {
		method = "PATCH"
	}
	return v.openMethod(ctx, method, path, body)
}

func (v connection) openMethod(ctx context.Context, method, path, body string) (io.ReadCloser, error) {
	return v.openWithType(ctx, method, path, body, "application/merge-patch+json")
}

func (v connection) openWithType(ctx context.Context, method, path, body, patchType string) (io.ReadCloser, error) {
	u, e := url.Parse(v.Server)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("需要有效的 HTTPS API Server 地址")
	}
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	decode := base64.StdEncoding.DecodeString
	if v.CA != "" {
		pem, e := decode(v.CA)
		conf.RootCAs = x509.NewCertPool()
		if e != nil || !conf.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("CA 证书无效")
		}
	}
	if v.Cert != "" || v.Key != "" {
		cert, a := decode(v.Cert)
		key, b := decode(v.Key)
		pair, e := tls.X509KeyPair(cert, key)
		if a != nil || b != nil || e != nil {
			return nil, errors.New("客户端证书或私钥无效")
		}
		conf.Certificates = []tls.Certificate{pair}
	}
	client := http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 12 * time.Second, TLSHandshakeTimeout: 12 * time.Second, TLSClientConfig: conf, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, e := http.NewRequestWithContext(ctx, method, v.Server+path, strings.NewReader(body))
	if e != nil {
		return nil, errors.New("请求地址无效")
	}
	if v.Token != "" {
		req.Header.Set("Authorization", "Bearer "+v.Token)
	}
	if method == "DELETE" || method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	} else if body != "" {
		req.Header.Set("Content-Type", patchType)
	}
	r, e := client.Do(req)
	if e != nil {
		return nil, fmt.Errorf("集群连接失败：%w", e)
	}
	if r.StatusCode/100 != 2 {
		defer r.Body.Close()
		if r.StatusCode == http.StatusUnprocessableEntity && strings.HasPrefix(path, "/apis/rbac.authorization.k8s.io/") {
			var status struct{ Message string }
			if json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&status) == nil && status.Message != "" {
				return nil, fmt.Errorf("%w · %.600s", apiStatus(r.StatusCode), status.Message)
			}
		}
		return nil, apiStatus(r.StatusCode)
	}
	return r.Body, nil
}
