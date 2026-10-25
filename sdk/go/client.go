// Package opengent 是 OpenGent 平台 API 的 Go 客户端（AGENTS.md §7）。
//
// 生成层在 gen 包（oapi-codegen，来自 server/api/openapi.yaml，不要手改）；本包是封装层：认证与令牌刷新、租户头、
// 重试与幂等、错误类型、分页、等待操作完成与事件流重连。资源命名空间取 OpenAPI 的 tag，方法名取 operationId 去掉
// 资源名词（createInstance → client.Instances.Create）。
//
//	c, err := opengent.New(opengent.Options{}) // 读取 OPENGENT_BASE_URL、OPENGENT_API_KEY、OPENGENT_TENANT
//	op, err := c.Instances.Create(ctx, gen.CreateInstanceRequest{Name: "dev", ProjectId: "prj_…"})
//	done, err := c.WaitForOperation(ctx, op.Operation.Id, opengent.WaitOptions{})
package opengent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/opengent7/opengent/sdk/go/gen"
)

// APIPrefix 是平台 API 的路径前缀。
const APIPrefix = "/api/v1"

// Options 是客户端配置；BaseURL、APIKey 与 Tenant 未设置时读取对应环境变量。
type Options struct {
	// BaseURL 是平台地址（不含 /api/v1），默认 OPENGENT_BASE_URL。
	BaseURL string
	// APIKey 是服务账号的 API Key 或个人 API Token（不刷新），默认 OPENGENT_API_KEY。
	APIKey string
	// AccessToken 是用户登录得到的访问令牌，优先于 APIKey。
	AccessToken string
	// RefreshToken 是用户登录得到的刷新令牌；未设置 APIKey 时 401 自动刷新一次。
	RefreshToken string
	// Tenant 是当前租户（ID 或 slug），注入 X-OpenGent-Tenant，默认 OPENGENT_TENANT。
	Tenant string
	// HTTPClient 默认是超时 60 秒的 http.Client。
	HTTPClient *http.Client
	// Retry 控制网络错误与 429 / 502 / 503 / 504 的重试：GET / HEAD，或已知支持幂等且带 key 的认证写请求。
	Retry RetryOptions
	// DisableAutoIdempotency 关闭为服务端支持幂等的认证写请求自动生成 Idempotency-Key。
	DisableAutoIdempotency bool
	// OnTokens 在 SetTokens（包括 Login）或刷新得到新令牌时调用，用于持久化。
	// 回调可能并发执行，持久化实现须自行同步。
	OnTokens func(Tokens)
}

// RetryOptions 是重试参数；零值表示默认（3 次、200ms 起、最长 5s）。
type RetryOptions struct {
	// Attempts 是每轮请求的最大尝试次数（含首次发送），非正数取 3。
	Attempts int
	// BaseDelay 是首次重试的等待时间，非正数取 200ms。
	BaseDelay time.Duration
	// MaxDelay 是指数退避的上限，非正数取 5s；Retry-After 可覆盖此值。
	MaxDelay time.Duration
}

// Tokens 是登录或刷新得到的令牌。
type Tokens struct {
	// AccessToken 用于后续请求的 Bearer 认证。
	AccessToken string
	// RefreshToken 用于 AccessToken 过期后的刷新，不作为普通请求的认证头。
	RefreshToken string
}

// Client 是 OpenGent 平台客户端，可并发使用。
type Client struct {
	resources
	// Raw 是生成层客户端（已带认证、租户与重试），用于封装层没有覆盖的场景。
	Raw *gen.ClientWithResponses

	raw         *gen.ClientWithResponses
	baseURL     string
	origin      *url.URL
	refreshPath string
	http        *http.Client
	opts        Options

	mu           sync.Mutex
	accessToken  string
	refreshToken string
	tenant       string
	tokenVersion uint64
	refreshTask  *tokenRefresh
}

// A refresh outlives any single waiter, but is bounded and canceled when nobody
// needs it. All fields except done are protected by Client.mu.
type tokenRefresh struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	success bool
}

// New 创建客户端。
func New(opts Options) (*Client, error) {
	base := firstNonEmpty(opts.BaseURL, os.Getenv("OPENGENT_BASE_URL"))
	if base == "" {
		return nil, errors.New("opengent: BaseURL is required (Options.BaseURL or OPENGENT_BASE_URL)")
	}
	u, err := url.Parse(strings.TrimRight(base, "/") + APIPrefix + "/auth/refresh")
	if err != nil {
		return nil, fmt.Errorf("opengent: invalid BaseURL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("opengent: BaseURL must be an absolute HTTP or HTTPS URL")
	}
	c := &Client{
		baseURL:      strings.TrimRight(base, "/"),
		origin:       u,
		refreshPath:  u.Path,
		opts:         opts,
		accessToken:  firstNonEmpty(opts.AccessToken, opts.APIKey, os.Getenv("OPENGENT_API_KEY")),
		refreshToken: opts.RefreshToken,
		tenant:       firstNonEmpty(opts.Tenant, os.Getenv("OPENGENT_TENANT")),
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	inner := hc.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	wrapped := *hc
	wrapped.Transport = &transport{c: c, next: inner}
	c.http = &wrapped
	raw, err := gen.NewClientWithResponses(c.baseURL+APIPrefix, gen.WithHTTPClient(c.http))
	if err != nil {
		return nil, fmt.Errorf("opengent: create generated client: %w", err)
	}
	c.raw, c.Raw = raw, raw
	c.resources = newResources(c)
	return c, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// SetTenant 切换当前租户。
func (c *Client) SetTenant(tenant string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tenant = tenant
}

// SetTokens 设置令牌（例如从持久化存储恢复），取消旧刷新并调用 OnTokens。
// RefreshToken 为空时保留已有刷新令牌。
func (c *Client) SetTokens(t Tokens) {
	c.mu.Lock()
	c.tokenVersion++
	if c.refreshTask != nil {
		c.refreshTask.cancel()
		c.refreshTask = nil
	}
	c.accessToken = t.AccessToken
	if t.RefreshToken != "" {
		c.refreshToken = t.RefreshToken
	}
	c.mu.Unlock()
	if c.opts.OnTokens != nil {
		c.opts.OnTokens(t)
	}
}

func (c *Client) state() (access, refresh, tenant string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accessToken, c.refreshToken, c.tenant
}

// Login 以邮箱与密码登录，令牌保存在客户端中（Refresh Token 以响应体下发）。
func (c *Client) Login(ctx context.Context, email, password string) (Tokens, error) {
	delivery := gen.LoginRequestRefreshTokenDelivery("body")
	device := "opengent-sdk-go"
	res, err := c.Auth.Login(ctx, gen.LoginRequest{
		Email: openapi_types.Email(email), Password: password, RefreshTokenDelivery: &delivery, Device: &device,
	})
	if err != nil {
		return Tokens{}, err
	}
	if res == nil {
		return Tokens{}, errors.New("opengent: login response is missing a json body")
	}
	t := Tokens{AccessToken: res.AccessToken}
	if res.RefreshToken != nil {
		t.RefreshToken = *res.RefreshToken
	}
	c.SetTokens(t)
	return t, nil
}

// refresh coalesces concurrent 401 responses without holding state locks during
// network I/O. Each caller can stop waiting independently of the shared request.
func (c *Client) refresh(ctx context.Context, used string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	c.mu.Lock()
	if c.accessToken != used && c.accessToken != "" {
		c.mu.Unlock()
		return true, nil
	}
	if c.refreshToken == "" || c.opts.APIKey != "" {
		c.mu.Unlock()
		return false, nil
	}
	flight := c.refreshTask
	if flight == nil {
		timeout := c.http.Timeout
		if timeout <= 0 {
			timeout = 60 * time.Second
		}
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		flight = &tokenRefresh{done: make(chan struct{}), cancel: cancel}
		c.refreshTask = flight
		go c.runRefresh(refreshCtx, flight, c.tokenVersion, c.refreshToken)
	}
	flight.waiters++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		flight.waiters--
		if flight.waiters == 0 {
			flight.cancel()
			if c.refreshTask == flight {
				c.refreshTask = nil
			}
		}
		c.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-flight.done:
		if err := ctx.Err(); err != nil {
			return false, err
		}
		c.mu.Lock()
		success := flight.success || (c.accessToken != used && c.accessToken != "")
		c.mu.Unlock()
		return success, nil
	}
}

func (c *Client) runRefresh(ctx context.Context, flight *tokenRefresh, version uint64, refreshToken string) {
	defer flight.cancel()
	tokens, rejected := c.fetchRefreshedTokens(ctx, refreshToken)
	c.mu.Lock()
	// SetTokens or a newer flight wins even if an old transport ignores cancellation.
	if c.refreshTask == flight && c.tokenVersion == version && ctx.Err() == nil {
		if tokens.AccessToken != "" {
			c.accessToken = tokens.AccessToken
			if tokens.RefreshToken != "" {
				c.refreshToken = tokens.RefreshToken
			}
			tokens.RefreshToken = c.refreshToken
			c.tokenVersion++
			flight.success = true
		} else if rejected {
			c.accessToken = ""
			c.tokenVersion++
		}
	}
	if c.refreshTask == flight {
		c.refreshTask = nil
	}
	close(flight.done)
	notify := flight.success
	c.mu.Unlock()
	if notify && c.opts.OnTokens != nil {
		c.opts.OnTokens(tokens)
	}
}

func (c *Client) fetchRefreshedTokens(ctx context.Context, refreshToken string) (Tokens, bool) {
	body, _ := json.Marshal(map[string]string{"refresh_token": refreshToken})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+APIPrefix+"/auth/refresh", bytes.NewReader(body))
	if err != nil {
		return Tokens{}, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	inner := c.http.Transport.(*transport).next
	resp, err := inner.RoundTrip(req)
	if err != nil {
		return Tokens{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Tokens{}, resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden
	}
	var t struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil || t.AccessToken == "" {
		return Tokens{}, false
	}
	return Tokens{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken}, false
}

// checkResponse 把非 2xx 响应转换为 *APIError。
func checkResponse(resp *http.Response, body []byte) error {
	if resp == nil {
		return errors.New("opengent: no response")
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return newAPIError(resp, body)
}

// Do 发送任意请求（路径相对 /api/v1，例如 "/instances"）。body 非 nil 时编码为 JSON，out 非 nil 时解码响应。
// 非 2xx 返回 *APIError。
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	u := c.baseURL + APIPrefix + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("opengent: encode request body: %w", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return fmt.Errorf("opengent: create request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("opengent: send request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("opengent: read response: %w", err)
	}
	if err := checkResponse(resp, raw); err != nil {
		return err
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("opengent: decode response: %w", err)
		}
	}
	return nil
}

// OperationPath 返回 operationId 对应的 HTTP 方法与路径模板（例如 "POST", "/instances/{instance}:start"）。
func OperationPath(operationID string) (method, path string, ok bool) {
	o, ok := operationTable[operationID]
	return o.Method, o.Path, ok
}
