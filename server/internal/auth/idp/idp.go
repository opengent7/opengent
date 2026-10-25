// Package idp 实现国内身份提供方（飞书、钉钉、企业微信）的网页登录（需求文档 §6.2，P1；M5 T5）。
//
// 这些平台不提供标准 OIDC（没有 ID Token 与发现文档），因此各自按开放平台的 OAuth 接口实现：授权地址、用授权码换取用户
// 身份、校验应用凭据。本包只做 HTTP 交互，不访问数据库；账号绑定、邮箱验证与角色映射沿用租户 SSO 的同一套流程。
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

// 支持的协议。
const (
	// Feishu 标识飞书 OAuth 登录协议。
	Feishu = "feishu"
	// DingTalk 标识钉钉 OAuth 登录协议。
	DingTalk = "dingtalk"
	// WeCom 标识企业微信 OAuth 登录协议。
	WeCom = "wecom"
)

// ErrNoEmail 表示身份提供方没有返回用户的邮箱（应用缺少邮箱权限或用户未设置邮箱）。
var ErrNoEmail = errors.New("the identity provider returned no email address")

// Identity 是身份提供方返回的用户信息。
type Identity struct {
	// Subject 在同一应用内稳定且唯一：飞书 open_id、钉钉 unionId、企业微信 userid。
	Subject string
	Email   string
	Name    string
	// OrgID 是用户所属的组织：飞书 tenant_key、钉钉 corpId、企业微信 corpid；平台未返回时为空。
	OrgID string
}

// Config 是一个应用的凭据。企业微信的 ClientID 是企业 ID（corpid），AgentID 是应用的 AgentId。
type Config struct {
	ClientID, ClientSecret, AgentID, RedirectURL string
}

// Endpoints 是各开放平台的地址，测试中替换为本地服务器。
type Endpoints struct {
	FeishuAccounts, FeishuOpen string
	DingTalkLogin, DingTalkAPI string
	WeComLogin, WeComAPI       string
	// WeComOpen 是企业微信客户端内网页授权（snsapi_privateinfo）的地址。
	WeComOpen string
}

// DefaultEndpoints 返回各平台的正式地址。
func DefaultEndpoints() Endpoints {
	return Endpoints{
		FeishuAccounts: "https://accounts.feishu.cn", FeishuOpen: "https://open.feishu.cn",
		DingTalkLogin: "https://login.dingtalk.com", DingTalkAPI: "https://api.dingtalk.com",
		WeComLogin: "https://login.work.weixin.qq.com", WeComAPI: "https://qyapi.weixin.qq.com",
		WeComOpen: "https://open.weixin.qq.com",
	}
}

// Provider 是一个国内身份提供方的应用。
type Provider interface {
	// AuthURL 返回登录跳转地址。challenge 是 PKCE S256 挑战值，不支持 PKCE 的平台忽略。
	AuthURL(state, challenge string) string
	// Exchange 用回调中的授权码换取用户身份。verifier 是 PKCE 校验值。
	Exchange(ctx context.Context, code, verifier string) (Identity, error)
	// CheckCredentials 用应用凭据换取应用级令牌，验证 Client ID / Secret 是否正确。
	CheckCredentials(ctx context.Context) error
	// AuthEndpoint 是授权页的地址（不含参数），用于连接测试的展示。
	AuthEndpoint() string
}

// InAppAuthenticator 是可选接口，由支持"在平台客户端内打开登录页"的身份提供方实现（目前只有企业微信，D-075）。
// 客户端内的网页授权能取得扫码登录拿不到的信息（企业微信 snsapi_privateinfo 的邮箱），回调与扫码登录共用 Exchange。
type InAppAuthenticator interface {
	// InAppClient 按浏览器的 User-Agent 判断登录页是否在平台客户端内打开。
	InAppClient(userAgent string) bool
	// InAppAuthURL 返回客户端内网页授权的跳转地址。
	InAppAuthURL(state string) string
}

// Protocols 返回支持的协议。
func Protocols() []string { return []string{Feishu, DingTalk, WeCom} }

// New 创建指定协议的 Provider。client 应是受限的出站客户端（只允许公网 HTTPS）。
func New(protocol string, cfg Config, client *http.Client, ep Endpoints) (Provider, error) {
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

// maxResponse 限制开放平台响应体的大小。
const maxResponse = 1 << 20

type httpClient struct{ client *http.Client }

// redactedCause 保留错误判定能力，但禁止底层错误原文进入日志。
// HTTP 重定向错误与 JSON 数字溢出错误都可能包含上游返回的凭据。
type redactedCause struct{ cause error }

// Error 只暴露错误类型，不调用底层错误的 Error 方法。
func (e redactedCause) Error() string { return fmt.Sprintf("details omitted (%T)", e.cause) }

// Unwrap 保留 errors.Is / As 对取消、超时和解码失败的判定能力。
func (e redactedCause) Unwrap() error { return e.cause }

// do 发送请求并把 JSON 响应解码到 out。HTTP 状态非 2xx 时返回错误（不包含响应原文，避免泄露令牌）。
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

// redact 去掉地址中的查询参数（其中可能有 access_token、corpsecret 或授权码）。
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
