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

const APIPrefix = "/api/v1"

type Options struct {
	BaseURL                string
	APIKey                 string
	AccessToken            string
	RefreshToken           string
	Tenant                 string
	HTTPClient             *http.Client
	Retry                  RetryOptions
	DisableAutoIdempotency bool
	OnTokens               func(Tokens)
}

type RetryOptions struct {
	Attempts  int
	BaseDelay time.Duration
	MaxDelay  time.Duration
}

type Tokens struct {
	AccessToken  string
	RefreshToken string
}

type Client struct {
	resources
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

type tokenRefresh struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	success bool
}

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

func (c *Client) SetTenant(tenant string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tenant = tenant
}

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
			c.refreshToken = ""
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

func checkResponse(resp *http.Response, body []byte) error {
	if resp == nil {
		return errors.New("opengent: no response")
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return newAPIError(resp, body)
}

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

func OperationPath(operationID string) (method, path string, ok bool) {
	o, ok := operationTable[operationID]
	return o.Method, o.Path, ok
}
