package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// client 访问平台 API 与实例域名。实例请求也发往 Gateway 的地址，只把 Host 改为实例域名：
// 这样不依赖 *.{env_domain} 的 DNS，也不会被系统代理拦截。
type client struct {
	base string
	http *http.Client
}

func newClient(base string) *client {
	return &client{
		base: strings.TrimRight(base, "/"),
		http: &http.Client{
			Timeout:       60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type response struct {
	status int
	header http.Header
	body   map[string]any
	raw    []byte
	err    error
}

func (r response) str(k string) string {
	s, _ := r.body[k].(string)
	return s
}

func (r response) code() string {
	e, _ := r.body["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

// opt 修改请求（令牌、租户、Host、额外请求头）。
type opt func(*http.Request)

func as(token, tenant string) opt {
	return func(r *http.Request) {
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if tenant != "" {
			r.Header.Set("X-OpenGent-Tenant", tenant)
		}
	}
}

func header(k, v string) opt { return func(r *http.Request) { r.Header.Set(k, v) } }

func host(h string) opt { return func(r *http.Request) { r.Host = h } }

// call 调用 /api/v1 下的接口。
func (c *client) call(method, path string, body any, opts ...opt) response {
	return c.do(method, "/api/v1"+path, body, opts...)
}

// do 发送请求到 Gateway 的任意路径。
func (c *client) do(method, path string, body any, opts ...opt) response {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return response{err: err}
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rd) //nolint:gosec // 命令行工具：平台地址由使用者配置
	if err != nil {
		return response{err: err}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, o := range opts {
		o(req)
	}
	resp, err := c.http.Do(req) //nolint:gosec // 同上
	if err != nil {
		return response{err: fmt.Errorf("%s %s: %w", method, path, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	out := response{status: resp.StatusCode, header: resp.Header, raw: raw}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

// login 登录并返回 Access Token。
func (c *client) login(email, password string) (string, error) {
	r := c.call(http.MethodPost, "/auth/login", map[string]any{"email": email, "password": password, "refresh_token_delivery": "body"})
	if r.err != nil {
		return "", r.err
	}
	if r.status != http.StatusOK {
		return "", fmt.Errorf("login %s: HTTP %d %s", email, r.status, r.code())
	}
	return r.str("access_token"), nil
}
