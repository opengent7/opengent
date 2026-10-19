package opengent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const tenantHeader = "X-OpenGent-Tenant"

var userAgent = "opengent-sdk-go/" + Version

var errCrossOriginRequest = errors.New("opengent: request URL must use the BaseURL origin")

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
	// Redirects pass through this transport again. Reject other origins before
	// injecting credentials or sending a replayable request body, including when
	// a caller supplies a permissive CheckRedirect or modifies a Raw request URL.
	if !sameOrigin(req.URL, t.c.origin) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errCrossOriginRequest
	}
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
	supported := t.c.supportsIdempotency(req)
	if !supported && req.Method != http.MethodGet && req.Method != http.MethodHead {
		// net/http also treats these headers as permission to replay on connection
		// failures. Unsupported operations must not acquire that permission.
		req.Header.Del("Idempotency-Key")
		req.Header.Del("X-Idempotency-Key")
	}
	// Only known operations covered by server-side deduplication may be replayed.
	if supported && !t.c.opts.DisableAutoIdempotency &&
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
	refreshed, refreshErr := t.c.refresh(req.Context(), access)
	if refreshErr != nil {
		_ = resp.Body.Close()
		return nil, refreshErr
	}
	if !refreshed {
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

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && urlPort(a) == urlPort(b)
}

func urlPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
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
	retryable := req.Method == http.MethodGet || req.Method == http.MethodHead ||
		(t.c.supportsIdempotency(req) && req.Header.Get("Authorization") != "" && req.Header.Get("Idempotency-Key") != "")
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
