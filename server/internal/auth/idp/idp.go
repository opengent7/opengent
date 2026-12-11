package idp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	Feishu   = "feishu"
	DingTalk = "dingtalk"
	WeCom    = "wecom"
)

var ErrNoEmail = errors.New("the identity provider returned no email address")

type Identity struct {
	// 应用内稳定唯一 ID：飞书 open_id、钉钉 unionId、企业微信 userid。
	Subject string
	Email   string
	Name    string
	OrgID   string
}

// 企业微信中 ClientID 为 corpid，AgentID 为应用 AgentId。
type Config struct {
	ClientID, ClientSecret, AgentID, RedirectURL string
}

type Endpoints struct {
	FeishuAccounts, FeishuOpen string
	DingTalkLogin, DingTalkAPI string
	WeComLogin, WeComAPI       string
	WeComOpen                  string
}

func DefaultEndpoints() Endpoints {
	return Endpoints{
		FeishuAccounts: "https://accounts.feishu.cn", FeishuOpen: "https://open.feishu.cn",
		DingTalkLogin: "https://login.dingtalk.com", DingTalkAPI: "https://api.dingtalk.com",
		WeComLogin: "https://login.work.weixin.qq.com", WeComAPI: "https://qyapi.weixin.qq.com",
		WeComOpen: "https://open.weixin.qq.com",
	}
}

type Provider interface {
	AuthURL(state, challenge string) string
	Exchange(ctx context.Context, code, verifier string) (Identity, error)
	CheckCredentials(ctx context.Context) error
	AuthEndpoint() string
}

type InAppAuthenticator interface {
	InAppClient(userAgent string) bool
	InAppAuthURL(state string) string
}

func Protocols() []string { return []string{Feishu, DingTalk, WeCom} }

// client 须为仅允许公网 HTTPS 的受限出站客户端。
func New(protocol string, cfg Config, client *http.Client, ep Endpoints) (Provider, error) {
	if client != nil && client.CheckRedirect == nil {
		copied := *client
		copied.CheckRedirect = func(*http.Request, []*http.Request) error {
			return errors.New("identity provider redirects are not allowed")
		}
		client = &copied
	}
	base := httpClient{client: client}
	switch protocol {
	case Feishu:
		return &feishu{cfg: cfg, c: base, ep: ep}, nil
	case DingTalk:
		return &dingtalk{cfg: cfg, c: base, ep: ep}, nil
	case WeCom:
		if cfg.AgentID == "" {
			return nil, errors.New("wecom requires an agent id")
		}
		return &wecom{cfg: cfg, c: base, ep: ep}, nil
	}
	return nil, fmt.Errorf("unsupported protocol %q", protocol)
}

const maxResponse = 1 << 20

type httpClient struct{ client *http.Client }

// 保留错误链判定能力但阻止底层错误原文（重定向/JSON 错误可能含凭据）进入日志。
type redactedCause struct{ cause error }

func (e redactedCause) Error() string { return fmt.Sprintf("details omitted (%T)", e.cause) }

func (e redactedCause) Unwrap() error { return e.cause }

// 非 2xx 禁止回显响应原文，防止泄露上游令牌。
func (h httpClient) do(ctx context.Context, method, u string, header http.Header, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return fmt.Errorf("create identity provider request: %w", redactedCause{cause: err})
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: request failed: %w", method, redact(u), redactedCause{cause: err})
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return fmt.Errorf("%s %s: read response: %w", method, redact(u), redactedCause{cause: err})
	}
	if len(data) > maxResponse {
		return fmt.Errorf("%s %s: response exceeds %d bytes", method, redact(u), maxResponse)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: HTTP %d", method, redact(u), resp.StatusCode)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: decode response: %w", method, redact(u), redactedCause{cause: err})
	}
	return nil
}

func redact(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i]
	}
	return u
}

func withQuery(base string, v url.Values) string { return base + "?" + v.Encode() }

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
