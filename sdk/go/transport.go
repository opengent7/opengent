package opengent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	randv2 "math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const tenantHeader = "X-OpenGent-Tenant"

var userAgent = "opengent-sdk-go/" + Version

var errCrossOriginRequest = errors.New("opengent: request URL must use the BaseURL origin")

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
	// external: net/http invokes RoundTrip again on redirects regardless of caller CheckRedirect.
	if !sameOrigin(req.URL, t.c.origin) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errCrossOriginRequest
	}
	req = req.Clone(req.Context())
	access, refreshToken, tenant := t.c.state()
	supported := t.c.supportsIdempotency(req)
	if !supported && req.Method != http.MethodGet && req.Method != http.MethodHead {
		// external: net/http auto-retries on connection failure when Idempotency-Key is present.
		req.Header.Del("Idempotency-Key")
		req.Header.Del("X-Idempotency-Key")
	}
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
	retryable := req.Method == http.MethodGet || req.Method == http.MethodHead ||
		(supported && req.Header.Get("Authorization") != "" && req.Header.Get("Idempotency-Key") != "")
	canRefresh := !explicitAuth && req.URL.Path != t.c.refreshPath && t.c.opts.APIKey == "" && refreshToken != ""
	if req.Body != nil && req.GetBody == nil && (retryable || canRefresh) {
		b, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(b))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
	}
	resp, err := t.withRetry(req, retryable)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || explicitAuth || req.URL.Path == t.c.refreshPath {
		return resp, err
	}
	// external: net/http cannot reuse a single-connection pool slot until the 401 body is drained and closed.
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("opengent: read unauthorized response: %w", err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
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
	return t.withRetry(again, retryable)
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

func (t *transport) withRetry(req *http.Request, retryable bool) (*http.Response, error) {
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
	delay := min(maxDelay, base)
	for attempt := 1; ; attempt++ {
		last := !retryable || attempt >= attempts
		// external: net/http RoundTripper owns closing the original request Body on the first send.
		r := req
		if attempt > 1 {
			var err error
			r, err = rewind(req)
			if err != nil {
				return nil, err
			}
		}
		resp, err := t.next.RoundTrip(r)
		waitDelay := jitterDuration(delay)
		switch {
		case err != nil:
			if last || req.Context().Err() != nil {
				return nil, err
			}
		case last || !retryableStatus(resp.StatusCode):
			return resp, nil
		default:
			if s, perr := strconv.Atoi(resp.Header.Get("Retry-After")); perr == nil && s > 0 {
				waitDelay = time.Duration(min(s, 60)) * time.Second
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			_ = resp.Body.Close()
		}
		if err := sleep(req.Context(), waitDelay); err != nil {
			return nil, err
		}
		delay = doubleDurationCapped(delay, maxDelay)
	}
}

func doubleDurationCapped(delay, maxDelay time.Duration) time.Duration {
	return delay + min(delay, maxDelay-delay)
}

func jitterDuration(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	half := d / 2
	if half <= 0 {
		return d
	}
	return half + randv2.N(half+1) //nolint:gosec // G404: 重试退避抖动无需密码学随机源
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
