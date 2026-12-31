package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

type recordingActivity struct {
	mu    sync.Mutex
	calls []string
	done  chan struct{}
}

func (r *recordingActivity) TouchActivity(_ context.Context, tenantID, instanceID string) error {
	r.mu.Lock()
	r.calls = append(r.calls, tenantID+"/"+instanceID)
	r.mu.Unlock()
	r.done <- struct{}{}
	return nil
}

func TestTouchIsThrottledPerInstance(t *testing.T) {
	rec := &recordingActivity{done: make(chan struct{}, 10)}
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	p := NewInstanceProxy(InstanceOptions{
		Logger: slog.New(slog.DiscardHandler), EnvDomain: "env.test", Activity: rec,
		Now: func() time.Time { return now },
	}).(*instanceProxy)
	a := Route{InstanceID: "ins_a", TenantID: "tnt_1"}
	wait := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			select {
			case <-rec.done:
			case <-time.After(2 * time.Second):
				t.Fatalf("expected %d touches", n)
			}
		}
	}
	p.touch(a, false)
	p.touch(a, false)
	p.touch(Route{InstanceID: "ins_b", TenantID: "tnt_1"}, false)
	wait(2)
	now = now.Add(activityInterval)
	p.touch(a, false)
	p.touch(a, true)
	wait(2)
	p.touch(Route{InstanceID: "ins_c"}, true)
	select {
	case <-rec.done:
		t.Fatal("route without tenant must not be recorded")
	case <-time.After(100 * time.Millisecond):
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	count := map[string]int{}
	for _, c := range rec.calls {
		count[c]++
	}
	if len(rec.calls) != 4 || count["tnt_1/ins_a"] != 3 || count["tnt_1/ins_b"] != 1 {
		t.Fatalf("touches: %v", rec.calls)
	}
}

func TestTouchDebounceIsTenantScoped(t *testing.T) {
	rec := &recordingActivity{done: make(chan struct{}, 10)}
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	p := NewInstanceProxy(InstanceOptions{
		Logger: slog.New(slog.DiscardHandler), EnvDomain: "env.test", Activity: rec,
		Now: func() time.Time { return now },
	}).(*instanceProxy)

	tenantA := Route{TenantID: "tenant-a", InstanceID: "ins_shared"}
	tenantB := Route{TenantID: "tenant-b", InstanceID: "ins_shared"}

	p.touch(tenantA, false)
	p.touch(tenantB, false)
	p.touch(tenantA, false)
	p.touch(tenantB, false)

	for range 2 {
		select {
		case <-rec.done:
		case <-time.After(2 * time.Second):
			t.Fatal("expected TouchActivity for both tenant-a and tenant-b")
		}
	}
	waitTouchWorkersIdle(t, p)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	count := map[string]int{}
	for _, c := range rec.calls {
		count[c]++
	}
	if len(rec.calls) != 2 || count["tenant-a/ins_shared"] != 1 || count["tenant-b/ins_shared"] != 1 {
		t.Fatalf("tenant-scoped touches = %v, want 1 each for tenant-a/ins_shared and tenant-b/ins_shared", rec.calls)
	}
}

func countTouchedEntries(p *instanceProxy) int {
	total := 0
	for i := range touchShardCount {
		s := &p.touched[i]
		s.mu.Lock()
		total += len(s.entries)
		s.mu.Unlock()
	}
	return total
}

func waitTouchWorkersIdle(t *testing.T, p *instanceProxy) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p.touchQMu.Lock()
		workers, qCount := p.touchWorkers, p.touchQCount
		p.touchQMu.Unlock()
		if workers == 0 && qCount == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	p.touchQMu.Lock()
	defer p.touchQMu.Unlock()
	t.Fatalf("touch workers did not drain: workers=%d qCount=%d busy=%d", p.touchWorkers, p.touchQCount, p.touchBusy)
}

func TestTouchOver10kActiveDebounceAndBoundedEviction(t *testing.T) {
	var calls atomic.Int64
	act := activityFunc(func(context.Context, string, string) error {
		calls.Add(1)
		return nil
	})
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	var clockNano atomic.Int64
	clockNano.Store(baseNow.UnixNano())
	p := NewInstanceProxy(InstanceOptions{
		Logger:   slog.New(slog.DiscardHandler),
		Activity: act,
		Now:      func() time.Time { return time.Unix(0, clockNano.Load()) },
	}).(*instanceProxy)

	const total = 15000
	routes := make([]Route, total)
	for i := range total {
		routes[i] = Route{TenantID: "tnt_1", InstanceID: fmt.Sprintf("ins_%026d", i)}
	}
	for _, r := range routes {
		key := touchKey{tenantID: r.TenantID, instanceID: r.InstanceID}
		s := &p.touched[touchShardIndex(key.tenantID, key.instanceID)]
		s.mu.Lock()
		if s.entries == nil {
			s.entries = make(map[touchKey]time.Time)
		}
		s.entries[key] = baseNow
		s.mu.Unlock()
	}

	clockNano.Store(baseNow.Add(10 * time.Second).UnixNano())
	p.touch(routes[0], false)
	waitTouchWorkersIdle(t, p)
	if got := calls.Load(); got != 0 {
		t.Fatalf("active instance touched within activityInterval: calls=%d, want 0", got)
	}

	p.touch(routes[0], true)
	waitTouchWorkersIdle(t, p)
	if got := calls.Load(); got != 1 {
		t.Fatalf("force=true touch did not fire: calls=%d, want 1", got)
	}
	if got := countTouchedEntries(p); got != total {
		t.Fatalf("active entries evicted prematurely: got %d, want %d", got, total)
	}

	clockNano.Store(baseNow.Add(2 * activityInterval).UnixNano())
	for i := range 2000 {
		p.touch(Route{TenantID: "tnt_1", InstanceID: fmt.Sprintf("ins_fresh_%020d", i)}, false)
	}
	waitTouchWorkersIdle(t, p)
	afterEvict := countTouchedEntries(p)
	if afterEvict >= total {
		t.Fatalf("expired entries were not incrementally evicted: got %d (started %d)", afterEvict, total)
	}
	maxExpected := touchShardCount*touchShardEvictThreshold + 2000
	if afterEvict > maxExpected {
		t.Fatalf("entries after eviction = %d, want <= %d", afterEvict, maxExpected)
	}

	t.Run("backward_clock_step_does_not_wedge_eviction", func(t *testing.T) {
		var s touchShard
		t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		s.entries = make(map[touchKey]time.Time, touchShardEvictThreshold+40)
		for i := range touchShardEvictThreshold + 40 {
			s.entries[touchKey{tenantID: "tnt_1", instanceID: fmt.Sprintf("ins_%d", i)}] = t0
		}
		s.lastSweep = t0.Add(time.Hour)
		s.record(touchKey{tenantID: "tnt_1", instanceID: "ins_new"}, t0.Add(2*activityInterval), false)
		if len(s.entries) >= touchShardEvictThreshold+40 {
			t.Fatalf("backward clock step wedged sweep: len=%d", len(s.entries))
		}
	})

	t.Run("hard_cap_bounds_memory_under_extreme_unique_churn", func(t *testing.T) {
		var s touchShard
		t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		for i := range touchShardHardMax + 250 {
			s.record(touchKey{tenantID: "tnt_1", instanceID: fmt.Sprintf("ins_%d", i)}, t0, false)
		}
		if len(s.entries) > touchShardHardMax {
			t.Fatalf("shard exceeded hard cap: len=%d, cap=%d", len(s.entries), touchShardHardMax)
		}
	})
}

type activityFunc func(ctx context.Context, tenantID, instanceID string) error

func (f activityFunc) TouchActivity(ctx context.Context, tenantID, instanceID string) error {
	return f(ctx, tenantID, instanceID)
}

func TestTouchBoundedWorkersNoHeadOfLineBlocking(t *testing.T) {
	t.Run("slow_first_touch_does_not_block_second_touch", func(t *testing.T) {
		blockFirst := make(chan struct{})
		firstStarted := make(chan struct{}, 1)
		secondDone := make(chan struct{}, 1)
		p := NewInstanceProxy(InstanceOptions{
			Logger: slog.New(slog.DiscardHandler),
			Activity: activityFunc(func(_ context.Context, _, instanceID string) error {
				if instanceID == "ins_slow" {
					firstStarted <- struct{}{}
					<-blockFirst
					return nil
				}
				if instanceID == "ins_fast" {
					secondDone <- struct{}{}
				}
				return nil
			}),
		}).(*instanceProxy)

		p.touch(Route{TenantID: "tnt_1", InstanceID: "ins_slow"}, true)
		<-firstStarted
		p.touch(Route{TenantID: "tnt_1", InstanceID: "ins_fast"}, true)

		select {
		case <-secondDone:
		case <-time.After(2 * time.Second):
			close(blockFirst)
			t.Fatal("fast touch was head-of-line blocked behind slow touch")
		}
		close(blockFirst)
		waitTouchWorkersIdle(t, p)
	})

	t.Run("worker_concurrency_and_queue_stay_strictly_bounded", func(t *testing.T) {
		release := make(chan struct{})
		var (
			inFlight atomic.Int32
			peak     atomic.Int32
			doneCnt  atomic.Int64
		)
		p := NewInstanceProxy(InstanceOptions{
			Logger: slog.New(slog.DiscardHandler),
			Activity: activityFunc(func(context.Context, string, string) error {
				cur := inFlight.Add(1)
				for {
					prev := peak.Load()
					if cur <= prev || peak.CompareAndSwap(prev, cur) {
						break
					}
				}
				<-release
				inFlight.Add(-1)
				doneCnt.Add(1)
				return nil
			}),
		}).(*instanceProxy)

		totalSent := touchQueueLimit + touchMaxWorkers + 500
		for i := range totalSent {
			p.touch(Route{TenantID: "tnt_1", InstanceID: fmt.Sprintf("ins_%d", i)}, true)
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && inFlight.Load() < touchMaxWorkers {
			time.Sleep(2 * time.Millisecond)
		}
		if got := peak.Load(); got > touchMaxWorkers {
			close(release)
			t.Fatalf("peak workers = %d, exceeds bound %d", got, touchMaxWorkers)
		}
		if got := inFlight.Load(); got != touchMaxWorkers {
			close(release)
			t.Fatalf("inFlight = %d, want %d while saturated", got, touchMaxWorkers)
		}

		close(release)
		waitTouchWorkersIdle(t, p)
		if got := peak.Load(); got > touchMaxWorkers {
			t.Fatalf("peak workers after drain = %d, exceeds bound %d", got, touchMaxWorkers)
		}
		if got := doneCnt.Load(); got == 0 || got > int64(totalSent) {
			t.Fatalf("unexpected completed touch count: %d", got)
		}
	})

	t.Run("zero_value_instance_proxy_touch_and_ws_do_not_panic", func(t *testing.T) {
		done := make(chan struct{}, 1)
		p := &instanceProxy{
			o: InstanceOptions{
				Activity: activityFunc(func(context.Context, string, string) error {
					done <- struct{}{}
					return nil
				}),
				MaxWebSockets: 2,
			},
		}
		p.touch(Route{TenantID: "tnt_1", InstanceID: "ins_zero"}, true)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("zero-value proxy touch did not execute")
		}
		rel1, ok1 := p.acquireWebSocket("ins_zero")
		rel2, ok2 := p.acquireWebSocket("ins_zero")
		_, ok3 := p.acquireWebSocket("ins_zero")
		if !ok1 || !ok2 || ok3 {
			t.Fatalf("acquireWebSocket = (%v, %v, %v), want (true, true, false)", ok1, ok2, ok3)
		}
		rel1()
		rel2()
		waitTouchWorkersIdle(t, p)
	})
}

func TestAcquireWebSocketMaxLimitConcurrentWithTouchRace(t *testing.T) {
	const (
		maxWS  = 5
		active = 15000
	)
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	p := NewInstanceProxy(InstanceOptions{
		Logger:        slog.New(slog.DiscardHandler),
		Activity:      benchNoopActivity{},
		MaxWebSockets: maxWS,
		Now:           func() time.Time { return baseNow.Add(10 * time.Second) },
	}).(*instanceProxy)

	routes := make([]Route, active)
	for i := range active {
		routes[i] = Route{TenantID: "tnt_1", InstanceID: fmt.Sprintf("ins_%026d", i)}
	}
	benchSeedTouched(p, routes, func(int) time.Time { return baseNow })

	var (
		currentWS atomic.Int32
		peakWS    atomic.Int32
		acquired  atomic.Int64
		rejected  atomic.Int64
		wg        sync.WaitGroup
	)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				rel, ok := p.acquireWebSocket("ins_hot")
				if !ok {
					rejected.Add(1)
					continue
				}
				cur := currentWS.Add(1)
				for {
					prev := peakWS.Load()
					if cur <= prev || peakWS.CompareAndSwap(prev, cur) {
						break
					}
				}
				if cur > maxWS {
					t.Errorf("concurrent WebSockets = %d, exceeded MaxWebSockets=%d", cur, maxWS)
				}
				acquired.Add(1)
				time.Sleep(20 * time.Microsecond)
				currentWS.Add(-1)
				rel()
			}
		}()
	}
	for worker := range 10 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := range 300 {
				idx := (id*997 + iter) % active
				p.touch(routes[idx], iter%3 == 0)
			}
		}(worker)
	}
	wg.Wait()
	waitTouchWorkersIdle(t, p)

	if acquired.Load() == 0 || rejected.Load() == 0 {
		t.Fatalf("expected both acquires and rejections under contention: acquired=%d rejected=%d", acquired.Load(), rejected.Load())
	}
	if peakWS.Load() > maxWS {
		t.Fatalf("peakWS = %d, want <= %d", peakWS.Load(), maxWS)
	}
	p.wsMu.Lock()
	remaining := len(p.ws)
	p.wsMu.Unlock()
	if remaining != 0 {
		t.Fatalf("leaked ws map entries = %d, want 0", remaining)
	}
}

func TestShouldTouchInstanceRequest(t *testing.T) {
	wsHeaders := http.Header{
		"Connection": []string{"keep-alive, Upgrade"},
		"Upgrade":    []string{"WebSocket"},
	}
	newReq := func(method, rawURL string, hdr http.Header) *http.Request {
		r := httptest.NewRequest(method, rawURL, nil)
		for k, vs := range hdr {
			for _, v := range vs {
				r.Header.Add(k, v)
			}
		}
		return r
	}
	rawPathReq := func(method, path, rawPath string) *http.Request {
		return &http.Request{
			Method: method,
			URL:    &url.URL{Path: path, RawPath: rawPath},
			Header: http.Header{},
		}
	}

	cases := []struct {
		name string
		req  *http.Request
		want bool
	}{
		{"nil_request", nil, false},
		{"nil_url", &http.Request{Method: http.MethodGet}, false},
		{"ws_upgrade_rpc", newReq(http.MethodGet, "https://ins.env.test/ws", wsHeaders), false},
		{"ws_upgrade_preview_tunnel", newReq(http.MethodGet, "https://ins.env.test/api/preview/tunnel", wsHeaders), false},
		{"options_request", newReq(http.MethodOptions, "https://ins.env.test/api/rpc", nil), false},
		{"head_request", newReq(http.MethodHead, "https://ins.env.test/api/orchestration", nil), false},
		{"well_known_descriptor", newReq(http.MethodGet, "https://ins.env.test/.well-known/t3/environment", nil), false},
		{"well_known_uppercase_trailing", newReq(http.MethodGet, "https://ins.env.test/.WELL-KNOWN/T3/ENVIRONMENT/", nil), false},
		{"well_known_oauth_meta", newReq(http.MethodGet, "https://ins.env.test/.well-known/oauth-protected-resource", nil), false},
		{"well_known_oauth_server", newReq(http.MethodGet, "https://ins.env.test/.well-known/oauth-authorization-server", nil), false},
		{"auth_session", newReq(http.MethodGet, "https://ins.env.test/api/auth/session", nil), false},
		{"auth_browser_session", newReq(http.MethodPost, "https://ins.env.test/api/auth/browser-session", nil), false},
		{"ws_ticket_bare", newReq(http.MethodPost, "https://ins.env.test/api/auth/websocket-ticket", nil), false},
		{"ws_ticket_rpc", newReq(http.MethodPost, "https://ins.env.test/api/auth/websocket-ticket/rpc", nil), false},
		{"ws_ticket_media", newReq(http.MethodPost, "https://ins.env.test/api/auth/websocket-ticket/media", nil), false},
		{"ws_ticket_encoded_rawpath", rawPathReq(http.MethodPost, "/api/auth/websocket-ticket/rpc", "/api/auth/%77ebsocket-ticket/rpc"), false},
		{"ws_ticket_double_encoded_rawpath", rawPathReq(http.MethodPost, "/api/auth/%77ebsocket-ticket/rpc", "/api/auth/%2577ebsocket-ticket/rpc"), false},
		{"ws_ticket_double_slash", newReq(http.MethodPost, "https://ins.env.test//api/auth/websocket-ticket//rpc", nil), false},
		{"ws_ticket_backslash_alias", rawPathReq(http.MethodPost, `/api\auth\websocket-ticket\rpc`, ""), false},
		{"oauth_token", newReq(http.MethodPost, "https://ins.env.test/oauth/token", nil), false},
		{"preview_tunnel_probe", newReq(http.MethodGet, "https://ins.env.test/api/preview/tunnel", nil), false},
		{"project_favicon", newReq(http.MethodGet, "https://ins.env.test/api/project-favicon?cwd=/workspace", nil), false},
		{"orchestration_shell_get", newReq(http.MethodGet, "https://ins.env.test/api/orchestration/shell", nil), false},
		{"orchestration_thread_get", newReq(http.MethodGet, "https://ins.env.test/api/orchestration/threads/thr_1", nil), false},
		{"orchestration_thread_bounded_get", newReq(http.MethodGet, "https://ins.env.test/api/orchestration/threads/thr_1/bounded", nil), false},
		{"orchestration_thread_history_get", newReq(http.MethodGet, "https://ins.env.test/api/orchestration/threads/thr_1/history", nil), false},
		{"orchestration_thread_transcript_get", newReq(http.MethodGet, "https://ins.env.test/api/orchestration/threads/thr_1/transcript", nil), false},
		{"projects_list_get", newReq(http.MethodGet, "https://ins.env.test/api/projects", nil), false},
		{"orchestration_exact_get", newReq(http.MethodGet, "https://ins.env.test/api/orchestration?x=1", nil), true},
		{"orchestration_shell_post", newReq(http.MethodPost, "https://ins.env.test/api/orchestration/shell", nil), true},
		{"orchestration_thread_post", newReq(http.MethodPost, "https://ins.env.test/api/orchestration/threads/thr_1", nil), true},
		{"projects_mutate_post", newReq(http.MethodPost, "https://ins.env.test/api/projects/mutate", nil), true},
		{"mcp_post", newReq(http.MethodPost, "https://ins.env.test/mcp", nil), true},
		{"mcp_get", newReq(http.MethodGet, "https://ins.env.test/mcp", nil), true},
		{"preview_open_post", newReq(http.MethodPost, "https://ins.env.test/api/preview/open", nil), true},
		{"pr_diff_post", newReq(http.MethodPost, "https://ins.env.test/api/pull-requests/diff", nil), true},
		{"attachments_post", newReq(http.MethodPost, "https://ins.env.test/api/attachments", nil), true},
		{"malformed_escape_active", rawPathReq(http.MethodPost, "/api/%ZZ", ""), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldTouchInstanceRequest(tc.req); got != tc.want {
				t.Fatalf("shouldTouchInstanceRequest(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestInstanceProxyPassiveAndWebSocketRequestsDoNotTouchActivity(t *testing.T) {
	instID := ids.New(ids.Instance)
	rec := &recordingActivity{done: make(chan struct{}, 10)}
	authz := &routeReturningAuthorizer{
		route: Route{
			InstanceID: instID,
			TenantID:   ids.New(ids.Tenant),
			NodeID:     ids.New(ids.Node),
			UserID:     ids.New(ids.User),
			SessionID:  ids.New(ids.Session),
			AccessKind: "owner",
		},
	}
	p := NewInstanceProxy(InstanceOptions{
		Logger:                       slog.New(slog.DiscardHandler),
		EnvDomain:                    "env.test",
		Authorizer:                   authz,
		Activity:                     rec,
		WebSocketReauthorizeInterval: 10 * time.Millisecond,
	}).(*instanceProxy)
	p.proxy = httputilOKProxy()

	passiveReqs := []struct {
		method string
		path   string
		ws     bool
	}{
		{http.MethodGet, "/.well-known/t3/environment", false},
		{http.MethodPost, "/api/auth/websocket-ticket/rpc", false},
		{http.MethodPost, "/api/auth/websocket-ticket/media", false},
		{http.MethodGet, "/api/auth/session", false},
		{http.MethodGet, "/api/preview/tunnel", false},
		{http.MethodGet, "/api/project-favicon", false},
		{http.MethodGet, "/api/orchestration/shell", false},
		{http.MethodGet, "/api/orchestration/threads/thr_1/bounded", false},
		{http.MethodGet, "/ws", true},
	}
	for _, pr := range passiveReqs {
		req := httptest.NewRequest(pr.method, "https://"+instID+".env.test"+pr.path, nil)
		req.Header.Set(AuthorizationHeader, "Bearer token")
		if pr.ws {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		}
		rw := httptest.NewRecorder()
		p.ServeHTTP(rw, req)
		if rw.Code != http.StatusOK {
			t.Fatalf("%s %s status = %d, want 200", pr.method, pr.path, rw.Code)
		}
	}
	waitTouchWorkersIdle(t, p)
	rec.mu.Lock()
	gotPassive := len(rec.calls)
	rec.mu.Unlock()
	if gotPassive != 0 {
		t.Fatalf("passive/ws requests touched activity %d times, want 0 (%v)", gotPassive, rec.calls)
	}

	activeReq := httptest.NewRequest(http.MethodPost, "https://"+instID+".env.test/api/projects/mutate", nil)
	activeReq.Header.Set(AuthorizationHeader, "Bearer token")
	rw := httptest.NewRecorder()
	p.ServeHTTP(rw, activeReq)
	if rw.Code != http.StatusOK {
		t.Fatalf("active request status = %d, want 200", rw.Code)
	}
	select {
	case <-rec.done:
	case <-time.After(2 * time.Second):
		t.Fatal("active request did not touch activity")
	}
	waitTouchWorkersIdle(t, p)
	rec.mu.Lock()
	gotActive := len(rec.calls)
	rec.mu.Unlock()
	if gotActive != 1 {
		t.Fatalf("active request touch count = %d, want 1", gotActive)
	}
}

func httputilOKProxy() *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(*httputil.ProxyRequest) {},
		Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       http.NoBody,
			}, nil
		}),
	}
}
