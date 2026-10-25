package connector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

type recorded struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorded) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, s)
}

func (r *recorded) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func testClient(t *testing.T, h http.HandlerFunc, allow ...Endpoint) (*ManagementClient, *url.URL, *recorded) {
	t.Helper()
	rec := &recorded{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r.Method + " " + r.URL.Path)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	c := New(Backend{PluginKey: "test", Version: "1.0.0", BackendVersions: []string{"v1.2.3"}, ManagementEndpoints: allow}, Options{
		Clock: clocktest.New(time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)),
	})
	base, _ := url.Parse(srv.URL + "/v1")
	return c.mgmt, base, rec
}

// TestManagementClientAllowlist 覆盖允许列表：列表之外的方法或路径不发请求（internal，包装 ErrEndpointNotAllowed）；列表中的请求
// 只带调用方给的认证头与客户端自己的 Accept / User-Agent。
func TestManagementClientAllowlist(t *testing.T) {
	var gotHeader http.Header
	c, base, rec := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Clone()
		_, _ = io.WriteString(w, `{}`)
	}, Endpoint{Method: http.MethodGet, Path: "/api/usage/token/"})
	ctx := context.Background()
	for _, req := range []ManagementRequest{
		{Method: http.MethodPost, Path: "/api/usage/token/"},
		{Method: http.MethodGet, Path: "/api/token/1/key"},
		{Method: http.MethodGet, Path: "/api/usage/token"},
		{Method: http.MethodGet, Path: "/api/usage/token/../../config.yaml"},
	} {
		_, err := c.Do(ctx, base, req)
		if modelgateway.Classify(err) != modelgateway.ErrorInternal || !errors.Is(err, ErrEndpointNotAllowed) {
			t.Fatalf("%s %s: %v", req.Method, req.Path, err)
		}
	}
	if calls := rec.all(); len(calls) != 0 {
		t.Fatalf("a refused request reached the backend: %v", calls)
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer SECRET_KEY")
	res, err := c.Do(ctx, base, ManagementRequest{Method: http.MethodGet, Path: "/api/usage/token/", Header: h})
	if err != nil || res.Status != http.StatusOK {
		t.Fatalf("allowed request: %+v %v", res, err)
	}
	// a base ending in /v1 (an inference address) drops it: management APIs live at the backend's root
	if calls := rec.all(); len(calls) != 1 || calls[0] != "GET /api/usage/token/" {
		t.Fatalf("calls %v", calls)
	}
	if gotHeader.Get("Authorization") != "Bearer SECRET_KEY" || gotHeader.Get("Accept") != "application/json" ||
		!strings.HasPrefix(gotHeader.Get("User-Agent"), "opengent-model-gateway-connector/test/") || gotHeader.Get("Cookie") != "" {
		t.Fatalf("headers %v", gotHeader)
	}
}

// TestManagementClientLimits 覆盖上限与分类：不跟随重定向（3xx 为 upstream_http，重定向目标没有被请求）、正文超过 8 MiB 为
// upstream_http、状态码分类；错误文本不含后端地址与错误正文。
func TestManagementClientLimits(t *testing.T) {
	status := 0
	big := false
	c, base, rec := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/elsewhere":
			_, _ = io.WriteString(w, `{}`)
		case big:
			_, _ = io.WriteString(w, `{"x":"`+strings.Repeat("a", MaxManagementBody)+`"}`)
		case status == http.StatusFound:
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case status != 0:
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"message":"SECRET_BACKEND_ERROR"}`)
		}
	}, Endpoint{Method: http.MethodGet, Path: "/x"})
	ctx := context.Background()
	for st, want := range map[int]modelgateway.ErrorClass{
		http.StatusFound: modelgateway.ErrorUpstreamHTTP, http.StatusUnauthorized: modelgateway.ErrorManagementForbidden,
		http.StatusForbidden: modelgateway.ErrorManagementForbidden, http.StatusNotFound: modelgateway.ErrorUnsupported,
		http.StatusLocked: modelgateway.ErrorBackendPrecondition, http.StatusPreconditionFailed: modelgateway.ErrorBackendPrecondition,
		http.StatusTooManyRequests: modelgateway.ErrorRateLimited, http.StatusBadRequest: modelgateway.ErrorBadRequest,
		http.StatusBadGateway: modelgateway.ErrorUpstreamHTTP,
	} {
		status = st
		_, err := c.Do(ctx, base, ManagementRequest{Method: http.MethodGet, Path: "/x"})
		if got := modelgateway.Classify(err); got != want {
			t.Errorf("status %d: %s, want %s", st, got, want)
		}
		if err != nil && (strings.Contains(err.Error(), "SECRET_") || strings.Contains(err.Error(), base.Host)) {
			t.Errorf("status %d: error text %q", st, err)
		}
	}
	for _, call := range rec.all() {
		if call == "GET /elsewhere" {
			t.Fatal("a redirect was followed")
		}
	}
	status, big = 0, true
	if _, err := c.Do(ctx, base, ManagementRequest{Method: http.MethodGet, Path: "/x"}); modelgateway.Classify(err) != modelgateway.ErrorUpstreamHTTP {
		t.Fatalf("oversized body: %v", err)
	}
}

// TestManagementClientTimeout 覆盖 10 秒上限之内的期限：后端不回应时以 upstream_unreachable 结束（调用方的 ctx 更短时以它为准）。
func TestManagementClientTimeout(t *testing.T) {
	c, base, _ := testClient(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, Endpoint{Method: http.MethodGet, Path: "/x"})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := c.Do(ctx, base, ManagementRequest{Method: http.MethodGet, Path: "/x"})
	if modelgateway.Classify(err) != modelgateway.ErrorUpstreamUnreachable {
		t.Fatalf("stalled backend: %v", err)
	}
}

func TestManagementURL(t *testing.T) {
	for _, tc := range []struct{ base, path, want string }{
		{"https://napi.example.com", "/api/usage/token/", "https://napi.example.com/api/usage/token/"},
		{"https://napi.example.com/", "/api/usage/token/", "https://napi.example.com/api/usage/token/"},
		{"https://napi.example.com/v1", "/v1/usage", "https://napi.example.com/v1/usage"},
		{"https://gw.example.com/sub2api/v1/", "/v1/usage", "https://gw.example.com/sub2api/v1/usage"},
		{"https://u:p@gw.example.com/x?y=1#f", "/api/v1/settings/public", "https://gw.example.com/x/api/v1/settings/public"},
	} {
		base, _ := url.Parse(tc.base)
		u, ok := managementURL(base, tc.path, nil)
		if !ok || u.String() != tc.want {
			t.Errorf("%s + %s = %v %v, want %s", tc.base, tc.path, u, ok, tc.want)
		}
	}
	for _, tc := range []struct{ base, path string }{
		{"ftp://x.example.com", "/a"}, {"https://x.example.com", "a"}, {"https://x.example.com", "/a/../b"}, {"https:///x", "/a"},
	} {
		base, _ := url.Parse(tc.base)
		if _, ok := managementURL(base, tc.path, nil); ok {
			t.Errorf("%s + %s accepted", tc.base, tc.path)
		}
	}
}

// TestVersionGate 覆盖版本门（D7）：读结果在版本不同或读不到时带 version_mismatch 警告；写操作只在锁定版本上允许。
func TestVersionGate(t *testing.T) {
	c, _, _ := testClient(t, func(http.ResponseWriter, *http.Request) {})
	for _, tc := range []struct {
		observed string
		match    bool
	}{{"v1.2.3", true}, {"1.2.3", true}, {"V1.2.3", true}, {"v1.2.4", false}, {"", false}, {"v1.2.3\n", true}, {"bad version!\x01", false}} {
		m := c.Meta(tc.observed)
		warned := len(m.Warnings) == 1 && m.Warnings[0] == modelgateway.WarningVersionMismatch
		if warned == tc.match || m.Source != modelgateway.SourceBackendReported || m.ObservedAt.IsZero() {
			t.Errorf("%q: %+v", tc.observed, m)
		}
		if err := WriteAllowed(tc.observed, []string{"v1.2.3"}); (err == nil) != tc.match ||
			(err != nil && modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition) {
			t.Errorf("%q: write gate %v", tc.observed, err)
		}
	}
	if m := c.Meta(strings.Repeat("9", 65)); m.BackendVersion != "" {
		t.Fatalf("an oversized version was kept: %q", m.BackendVersion)
	}
}

// TestConnectorManagementTier 覆盖 connector 对 Host 给出的目标的校验：后端不提供的能力、级别与 manifest 不同的目标为
// unsupported，没有凭据为 management_not_configured；不发任何请求。
func TestConnectorManagementTier(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer srv.Close()
	base, _ := url.Parse(srv.URL)
	quota := func(context.Context, *ManagementClient, modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
		calls++
		return modelgateway.BackendQuota{}, nil
	}
	c := New(Backend{
		PluginKey: "test", CapabilityTiers: map[string]modelgateway.ManagementTier{modelgateway.CapabilityQuotaRead: modelgateway.TierDedicated},
		Management: ManagementOps{Quota: quota},
	}, Options{})
	ctx := context.Background()
	cred := modelgateway.Credential{Value: "SECRET_KEY"}
	for i, tc := range []struct {
		t    modelgateway.ManagementTarget
		want modelgateway.ErrorClass
	}{
		{modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierInference, Credential: cred}, modelgateway.ErrorUnsupported},
		{modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated}, modelgateway.ErrorManagementNotConfigured},
		{modelgateway.ManagementTarget{Tier: modelgateway.TierDedicated, Credential: cred}, modelgateway.ErrorBadRequest},
	} {
		if _, err := c.ReadQuota(ctx, tc.t); modelgateway.Classify(err) != tc.want {
			t.Errorf("case %d: %v, want %s", i, err, tc.want)
		}
	}
	if _, err := c.ReadUsage(ctx, modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: cred}, modelgateway.UsageRange{}); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("usage: %v", err)
	}
	if _, err := c.ReadPricing(ctx, modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: cred}); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("pricing: %v", err)
	}
	if calls != 0 {
		t.Fatalf("%d calls", calls)
	}
	if _, err := c.ReadQuota(ctx, modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: cred}); err != nil || calls != 1 {
		t.Fatal(fmt.Sprint(err, calls))
	}
}

// TestEndpointIDSegment 覆盖允许列表中的 {id} 段：只匹配 1–19 位十进制数字，不匹配其他文本、空段、多段或 . / ..。
func TestEndpointIDSegment(t *testing.T) {
	c, _, _ := testClient(t, func(http.ResponseWriter, *http.Request) {}, Endpoint{Method: http.MethodGet, Path: "/api/v1/admin/groups/" + IDSegment})
	for path, want := range map[string]bool{
		"/api/v1/admin/groups/7": true, "/api/v1/admin/groups/1234567890123456789": true,
		"/api/v1/admin/groups/12345678901234567890": false, "/api/v1/admin/groups/x": false, "/api/v1/admin/groups/": false,
		"/api/v1/admin/groups/7/api-keys": false, "/api/v1/admin/groups/..": false, "/api/v1/admin/groups/-1": false,
		"/api/v1/admin/groups": false,
	} {
		if got := c.Allowed(http.MethodGet, path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
	if c.Allowed(http.MethodPut, "/api/v1/admin/groups/7") {
		t.Error("another method")
	}
}

// TestAuthFailureLimitConcurrent 覆盖认证失败保护在并发请求下的名额预留：失败次数连同在途请求一起计数，同一地址最多 Limit 个被拒
// 请求到达后端，其余等待在途请求结束后在本地拒绝；等待随 ctx 取消；被接受过的凭据随后失效也不例外；收到状态码即记账，慢正文的成功不清掉
// 其间的失败；名额用满时请求等待而不失败。
func TestAuthFailureLimitConcurrent(t *testing.T) {
	ep := Endpoint{Method: http.MethodGet, Path: "/api/x"}
	ctx := context.Background()
	// server answers 401 unless the credential is "good" (and not revoked); a request with ?hold=1 waits for the
	// gate before its answer, ?slow=1 sends 200 and waits for the gate before finishing its body
	type server struct {
		c       *ManagementClient
		base    *url.URL
		mu      sync.Mutex
		arrived int
		revoked bool
		gate    chan struct{}
		open    func()
	}
	newServer := func() *server {
		sv := &server{gate: make(chan struct{})}
		var once sync.Once
		sv.open = func() { once.Do(func() { close(sv.gate) }) }
		sv.c, sv.base, _ = testClient(t, func(w http.ResponseWriter, r *http.Request) {
			sv.mu.Lock()
			sv.arrived++
			ok := r.Header.Get("Authorization") == "Bearer good" && !sv.revoked
			sv.mu.Unlock()
			if r.URL.Query().Get("hold") != "" {
				<-sv.gate
			}
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("slow") != "" {
				_, _ = io.WriteString(w, `{"a":`)
				w.(http.Flusher).Flush()
				<-sv.gate
			}
			_, _ = io.WriteString(w, `{}`)
		}, ep)
		t.Cleanup(sv.open) // runs before the server closes, so a failing test never hangs on a held handler
		sv.c.limit = AuthFailureLimit{Limit: 4}
		return sv
	}
	arrivals := func(sv *server) int {
		sv.mu.Lock()
		defer sv.mu.Unlock()
		return sv.arrived
	}
	waitArrivals := func(sv *server, n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for arrivals(sv) < n {
			if time.Now().After(deadline) {
				t.Fatalf("%d of %d requests arrived", arrivals(sv), n)
			}
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond) // no more than n
		if got := arrivals(sv); got != n {
			t.Fatalf("%d requests arrived, want %d", got, n)
		}
	}
	do := func(ctx context.Context, sv *server, key, mode string) error {
		q := url.Values{}
		if mode != "" {
			q.Set(mode, "1")
		}
		_, err := sv.c.Do(ctx, sv.base, ManagementRequest{Method: http.MethodGet, Path: "/api/x", Query: q, Header: http.Header{"Authorization": {"Bearer " + key}}})
		return err
	}
	collect := func(errs chan error, n int) (paused int) {
		t.Helper()
		for range n {
			err := <-errs
			switch {
			case errors.Is(err, ErrAuthFailureLimit):
				paused++
			case modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden:
				t.Fatalf("rejected request: %v", err)
			}
		}
		return paused
	}

	// ten different wrong keys at once: four reach the backend, a canceled waiter gives up, the rest are refused
	sv := newServer()
	errs := make(chan error, 10)
	for i := range 10 {
		go func() { errs <- do(ctx, sv, fmt.Sprint("wrong-", i), "hold") }()
	}
	waitArrivals(sv, 4)
	cctx, cancel := context.WithCancel(ctx)
	waiter := make(chan error, 1)
	go func() { waiter <- do(cctx, sv, "wrong-waiter", "") }()
	cancel()
	if err := <-waiter; !errors.Is(err, context.Canceled) || modelgateway.Classify(err) != modelgateway.ErrorClientAborted {
		t.Fatalf("canceled waiter: %v", err)
	}
	sv.open()
	if paused := collect(errs, 10); paused != 6 || arrivals(sv) != 4 {
		t.Fatalf("%d paused, %d arrived", paused, arrivals(sv))
	}

	// a credential accepted before and revoked since: concurrent requests are bounded the same way
	sv = newServer()
	if err := do(ctx, sv, "good", ""); err != nil {
		t.Fatal(err)
	}
	sv.mu.Lock()
	sv.revoked = true
	sv.mu.Unlock()
	for range 8 {
		go func() { errs <- do(ctx, sv, "good", "hold") }()
	}
	waitArrivals(sv, 1+4)
	sv.open()
	if paused := collect(errs, 8); paused != 4 {
		t.Fatalf("revoked credential: %d paused, %d arrived", paused, arrivals(sv))
	}

	// a slow accepted body: failures counted while it is read are kept (three here, then one new key, then paused)
	sv = newServer()
	slow := make(chan error, 1)
	go func() { slow <- do(ctx, sv, "good", "slow") }()
	waitArrivals(sv, 1)
	for i := range 3 {
		if err := do(ctx, sv, fmt.Sprint("wrong-", i), ""); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden || errors.Is(err, ErrAuthFailureLimit) {
			t.Fatalf("wrong key %d: %v", i, err)
		}
	}
	sv.open()
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
	if err := do(ctx, sv, "wrong-new", ""); errors.Is(err, ErrAuthFailureLimit) {
		t.Fatalf("a new key's last try: %v", err)
	}
	if err := do(ctx, sv, "good", ""); !errors.Is(err, ErrAuthFailureLimit) || arrivals(sv) != 5 {
		t.Fatalf("after the slow body: %v (%d arrived)", err, arrivals(sv))
	}

	// more concurrent requests than slots with an accepted credential: they wait, none fails
	sv = newServer()
	done := make(chan error, 8)
	for range 8 {
		go func() { done <- do(ctx, sv, "good", "hold") }()
	}
	waitArrivals(sv, 4)
	sv.open()
	for range 8 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

// TestAuthFailureLimitCooldown（第 172 项）：默认（Cooldown 为 0）连续被拒达到上限后一直暂停，直到 Gateway 重启；Cooldown 大于 0 时
// 距最后一次被拒满 Cooldown 后自动解除、计数清零，之后又能有 Limit 个被拒请求到达后端；未满时仍暂停。
func TestAuthFailureLimitCooldown(t *testing.T) {
	ep := Endpoint{Method: http.MethodGet, Path: "/api/x"}
	ctx := context.Background()
	for _, cooldown := range []time.Duration{0, DefaultAuthFailureCooldown} {
		var arrived atomic.Int32
		c, base, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			arrived.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		}, ep)
		clk := clocktest.New(time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC))
		c.clock = clk.Now
		c.limit = AuthFailureLimit{Limit: 4, Cooldown: cooldown}
		do := func(key string) error {
			_, err := c.Do(ctx, base, ManagementRequest{Method: http.MethodGet, Path: "/api/x", Header: http.Header{"Authorization": {"Bearer " + key}}})
			return err
		}
		for i := range 4 {
			if err := do(fmt.Sprint("wrong-", i)); errors.Is(err, ErrAuthFailureLimit) {
				t.Fatalf("cooldown %s: request %d paused", cooldown, i)
			}
		}
		if err := do("next"); !errors.Is(err, ErrAuthFailureLimit) || arrived.Load() != 4 {
			t.Fatalf("cooldown %s: after the limit: %v (%d arrived)", cooldown, err, arrived.Load())
		}
		clk.Advance(DefaultAuthFailureCooldown - time.Second)
		if err := do("next"); !errors.Is(err, ErrAuthFailureLimit) {
			t.Fatalf("cooldown %s: released early: %v", cooldown, err)
		}
		clk.Advance(time.Second)
		err := do("next")
		if cooldown == 0 {
			if !errors.Is(err, ErrAuthFailureLimit) || arrived.Load() != 4 {
				t.Fatalf("restart mode released the pause: %v", err)
			}
			continue
		}
		if errors.Is(err, ErrAuthFailureLimit) || arrived.Load() != 5 {
			t.Fatalf("cooldown not released: %v (%d arrived)", err, arrived.Load())
		}
	}
}
