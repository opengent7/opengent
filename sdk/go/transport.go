package opengent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"time"
)

const tenantHeader = "X-OpenGent-Tenant"

var userAgent = "opengent-sdk-go/" + Version

// transport 为每个请求补充认证、租户与客户端标识，按需刷新令牌，并对幂等请求按退避重试。
type transport struct {
	c    *Client
	next http.RoundTripper
}

func retryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	// 请求体需要可以重放（重试与刷新令牌后重发）。
	if req.Body != nil && req.GetBody == nil {
		b, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(b))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
	}
	access, _, tenant := t.c.state()
	// 服务端只对已认证的写请求保存幂等记录：公开接口（登录、SSO 验证等）不自动添加，也就不会自动重试。
	if (req.Method == http.MethodPost || req.Method == http.MethodPatch) && !t.c.opts.DisableAutoIdempotency &&
		req.Header.Get("Idempotency-Key") == "" && (access != "" || req.Header.Get("Authorization") != "") {
		req.Header.Set("Idempotency-Key", newIdempotencyKey())
	}
	explicitAuth := req.Header.Get("Authorization") != ""
	if !explicitAuth && access != "" {
		req.Header.Set("Authorization", "Bearer "+access)
	}
	if tenant != "" && req.Header.Get(tenantHeader) == "" {
		req.Header.Set(tenantHeader, tenant)
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := t.withRetry(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || explicitAuth || req.URL.Path == t.c.refreshPath {
		return resp, err
	}
	if !t.c.refresh(req.Context(), access) {
		return resp, nil
	}
	_ = resp.Body.Close()
	again, err := rewind(req)
	if err != nil {
		return nil, err
	}
	newAccess, _, _ := t.c.state()
	again.Header.Set("Authorization", "Bearer "+newAccess)
	return t.withRetry(again)
}

func rewind(req *http.Request) (*http.Request, error) {
	r := req.Clone(req.Context())
	if req.GetBody != nil {
		b, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		r.Body = b
	}
	return r, nil
}

func (t *transport) withRetry(req *http.Request) (*http.Response, error) {
	o := t.c.opts.Retry
	attempts, base, maxDelay := o.Attempts, o.BaseDelay, o.MaxDelay
	if attempts <= 0 {
		attempts = 3
	}
	if base <= 0 {
		base = 200 * time.Millisecond
	}
	if maxDelay <= 0 {
		maxDelay = 5 * time.Second
	}
	retryable := req.Method == http.MethodGet || req.Method == http.MethodHead || req.Method == http.MethodPut ||
		req.Method == http.MethodDelete || req.Header.Get("Idempotency-Key") != ""
	for attempt := 1; ; attempt++ {
		last := !retryable || attempt >= attempts
		r, err := rewind(req)
		if err != nil {
			return nil, err
		}
		resp, err := t.next.RoundTrip(r)
		delay := min(maxDelay, base<<(attempt-1))
		switch {
		case err != nil:
			if last || req.Context().Err() != nil {
				return nil, err
			}
		case last || !retryableStatus(resp.StatusCode):
			return resp, nil
		default:
			if s, perr := strconv.Atoi(resp.Header.Get("Retry-After")); perr == nil && s > 0 {
				delay = min(time.Duration(s)*time.Second, 60*time.Second)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		if err := sleep(req.Context(), delay); err != nil {
			return nil, err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func newIdempotencyKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
