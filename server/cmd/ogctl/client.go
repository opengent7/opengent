package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 实例请求直连 Gateway 并覆写 Host 为实例域名，避免依赖 *.env_domain DNS 或被系统代理拦截。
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
	status    int
	header    http.Header
	body      map[string]any
	raw       []byte
	err       error
	decodeErr error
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

func (c *client) call(method, path string, body any, opts ...opt) response {
	r := c.do(method, "/api/v1"+path, body, opts...)
	if r.err == nil && r.decodeErr != nil {
		r.err = r.decodeErr
	}
	return r
}

func (c *client) do(method, path string, body any, opts ...opt) response {
	const maxResponseBody = 4 << 20

	var rd io.Reader
	contentType := "application/json"
	switch b := body.(type) {
	case nil:
	case rawBody:
		rd, contentType = bytes.NewReader(b.data), b.contentType
	default:
		raw, err := json.Marshal(body)
		if err != nil {
			return response{err: err}
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rd) //nolint:gosec // 命令行工具：平台地址由使用者配置
	if err != nil {
		return response{err: fmt.Errorf("create request: %w", redactRequestURL(err))}
	}
	// 会话建立路径含 og_ticket；错误中只保留路径，不能附带查询参数。
	requestPath := req.URL.EscapedPath()
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	for _, o := range opts {
		o(req)
	}
	resp, err := c.http.Do(req) //nolint:gosec // 同上
	if err != nil {
		return response{err: fmt.Errorf("%s %s: %w", method, requestPath, redactRequestURL(err))}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil {
		return response{status: resp.StatusCode, header: resp.Header, raw: raw, err: fmt.Errorf("read %s %s response: %w", method, requestPath, err)}
	}
	if len(raw) > maxResponseBody {
		return response{status: resp.StatusCode, header: resp.Header, raw: raw[:maxResponseBody], err: fmt.Errorf("read %s %s response: body exceeds %d bytes", method, requestPath, maxResponseBody)}
	}
	out := response{status: resp.StatusCode, header: resp.Header, raw: raw}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out.body); err != nil {
			// do 也用于 Runtime 的 HTML/纯文本响应；控制面 call 会提升为错误。
			out.decodeErr = fmt.Errorf("decode %s %s response: %w", method, requestPath, err)
		}
	}
	return out
}

func (c *client) login(email, password string) (string, error) {
	r := c.call(http.MethodPost, "/auth/login", map[string]any{"email": email, "password": password, "refresh_token_delivery": "body"})
	if r.err != nil {
		return "", r.err
	}
	if r.status != http.StatusOK {
		return "", fmt.Errorf("login %s: HTTP %d %s", email, r.status, r.code())
	}
	token := r.str("access_token")
	if strings.TrimSpace(token) == "" {
		return "", fmt.Errorf("login %s: response missing access_token", email)
	}
	return token, nil
}

type rawBody struct {
	contentType string
	data        []byte
}

func redactRequestURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}
