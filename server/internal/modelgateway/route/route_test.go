package route

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTestRegistry() (*Registry, *fakeClock) {
	clk := &fakeClock{now: time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)}
	return NewRegistry(Options{Clock: clk, StickyTTL: 10 * time.Minute, MaxSticky: 3, QueueWait: 50 * time.Millisecond, RPMWait: time.Second}), clk
}

// members: m0 (priority 0, accounts a1 a2, weight 3), m1 (priority 1, account b1, weight 1).
func testMembers() []Member {
	return []Member{
		{ProviderID: "mgw_b", PluginKey: "opengent", Protocol: wire.Chat, BackendModel: "gpt-x", Priority: 1, Weight: 1, Accounts: []string{"b1"}},
		{ProviderID: "mgw_a", PluginKey: "opengent", Protocol: wire.Anthropic, BackendModel: "claude-x", Priority: 0, Weight: 3, Accounts: []string{"a1", "a2"}},
	}
}

func whos(cs []Candidate) string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.AccountID
	}
	return strings.Join(out, ",")
}

func TestCandidatesExpandInPriorityOrder(t *testing.T) {
	cs := Candidates(testMembers(), nil)
	if got := whos(cs); got != "a1,a2,b1" {
		t.Fatalf("candidates %s", got)
	}
	if cs[0].Member != 1 || cs[1].Rank != 1 || cs[2].Protocol != wire.Chat || cs[0].Who() != "mgw_a/a1" {
		t.Fatalf("candidate fields %+v", cs)
	}
	only := Candidates(testMembers(), func(m Member) bool { return m.Protocol == wire.Chat })
	if whos(only) != "b1" {
		t.Fatalf("usable filter %s", whos(only))
	}
	if len(Candidates([]Member{{ProviderID: "mgw_x"}}, nil)) != 0 {
		t.Fatal("a member without accounts has no candidates")
	}
	// an external connection's credential is on the connection: one candidate without an account
	ext := Candidates([]Member{{ProviderID: "mgw_ext", PluginKey: "cliproxyapi", Conversion: "backend", ConnectionCredential: true, Accounts: []string{"ignored"}}}, nil)
	if len(ext) != 1 || ext[0].AccountID != "" || ext[0].Who() != "mgw_ext/" || ext[0].PluginKey != "cliproxyapi" || ext[0].Conversion != "backend" {
		t.Fatalf("connection credential candidates %+v", ext)
	}
}

func TestCandidatesUseAccountLimits(t *testing.T) {
	members := testMembers()
	for i := range members {
		members[i].Limits = Limits{MaxConcurrency: 4, MaxRPM: 60}
	}
	members[1].AccountLimits = map[string]Limits{"a2": {MaxConcurrency: 1, MaxRPM: 0}}
	got := map[string]Limits{}
	for _, c := range Candidates(members, nil) {
		got[c.AccountID] = c.Limits
	}
	want := map[string]Limits{"a1": {4, 60}, "a2": {1, 0}, "b1": {4, 60}}
	for acct, l := range want {
		if got[acct] != l {
			t.Errorf("%s: limits %+v, want %+v", acct, got[acct], l)
		}
	}
}

func TestOrderStrategies(t *testing.T) {
	cases := []struct {
		name     string
		strategy string
		fail     map[string]modelgateway.ErrorClass // account → failure before ordering
		want     []string                           // order per request
	}{
		{name: "order", strategy: StrategyOrder, want: []string{"a1,a2,b1", "a1,a2,b1"}},
		{
			name: "order rests the failed last", strategy: StrategyOrder,
			fail: map[string]modelgateway.ErrorClass{"a1": modelgateway.ErrorUpstreamHTTP}, want: []string{"a2,b1,a1"},
		},
		{
			name: "order: a bad request rests nobody", strategy: StrategyOrder,
			fail: map[string]modelgateway.ErrorClass{"a1": modelgateway.ErrorBadRequest}, want: []string{"a1,a2,b1"},
		},
		// Member-level smooth WRR: member A (weight 3, accounts a1 & a2) vs member B (weight 1, account b1)
		// spreads 3:1 across members (rotating a1/a2 within A) instead of skewing 6:1 by account count.
		{name: "weighted", strategy: StrategyWeighted, want: []string{
			"a1,a2,b1", "a2,a1,b1", "b1,a1,a2", "a1,a2,b1", "a2,a1,b1", "a1,a2,b1", "b1,a1,a2",
		}},
		{
			name: "weighted skips the resting", strategy: StrategyWeighted,
			fail: map[string]modelgateway.ErrorClass{"a1": modelgateway.ErrorUpstreamUnreachable},
			want: []string{"a2,b1,a1", "a2,b1,a1", "b1,a2,a1", "a2,b1,a1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg, _ := newTestRegistry()
			s := reg.Tenant("tnt_a")
			cs := Candidates(testMembers(), nil)
			for _, c := range cs {
				if class, ok := tc.fail[c.AccountID]; ok {
					s.Failed(c, class, 0)
				}
			}
			for i, want := range tc.want {
				if got := whos(s.Order(tc.strategy, "mrr_1", cs, "")); got != want {
					t.Fatalf("request %d: %s, want %s", i, got, want)
				}
			}
			if whos(cs) != "a1,a2,b1" {
				t.Fatal("Order must not modify its input")
			}
		})
	}
}

func TestRestDurations(t *testing.T) {
	cases := []struct {
		name  string
		class modelgateway.ErrorClass
		retry time.Duration
		times int
		want  time.Duration
		by    string
	}{
		{name: "first failure", class: modelgateway.ErrorUpstreamHTTP, times: 1, want: time.Minute, by: "backoff"},
		{name: "backoff doubles", class: modelgateway.ErrorUpstreamHTTP, times: 3, want: 4 * time.Minute, by: "backoff"},
		{name: "backoff bounded", class: modelgateway.ErrorUpstreamUnreachable, times: 9, want: longestRetry, by: "backoff"},
		{name: "rate limited", class: modelgateway.ErrorRateLimited, times: 1, want: time.Minute, by: "cooldown"},
		{name: "retry-after", class: modelgateway.ErrorRateLimited, retry: 5 * time.Minute, times: 1, want: 5 * time.Minute, by: "retry-after"},
		{name: "retry-after bounded", class: modelgateway.ErrorRateLimited, retry: 5 * time.Hour, times: 1, want: longestWait, by: "retry-after"},
		{name: "credential refused", class: modelgateway.ErrorAuth, times: 1, want: authRest, by: "auth"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg, clk := newTestRegistry()
			s := reg.Tenant("tnt_a")
			c := Candidates(testMembers(), nil)[0]
			var r Rest
			for range tc.times {
				r = s.Failed(c, tc.class, tc.retry)
			}
			if got := r.Until.Sub(clk.Now()); got != tc.want || r.By != tc.by {
				t.Fatalf("rest %v by %s, want %v by %s", got, r.By, tc.want, tc.by)
			}
			if _, ok := s.RestOf(c); !ok {
				t.Fatal("must rest")
			}
			clk.advance(tc.want)
			if _, ok := s.RestOf(c); ok {
				t.Fatal("rest must end")
			}
		})
	}
	// a rate limit right after its rest ended doubles; served clears it
	reg, clk := newTestRegistry()
	s := reg.Tenant("tnt_a")
	c := Candidates(testMembers(), nil)[0]
	s.Failed(c, modelgateway.ErrorRateLimited, 0)
	clk.advance(2 * time.Minute)
	if r := s.Failed(c, modelgateway.ErrorRateLimited, 0); r.Until.Sub(clk.Now()) != 2*time.Minute || r.By != "backoff" {
		t.Fatalf("second rate limit %+v", r)
	}
	s.Served(c)
	if _, ok := s.RestOf(c); ok {
		t.Fatal("served must end the rest")
	}
}

func TestShorterFailureDoesNotShortenExistingRest(t *testing.T) {
	reg, clk := newTestRegistry()
	s := reg.Tenant("tnt_a")
	c := Candidates(testMembers(), nil)[0]

	long := s.Failed(c, modelgateway.ErrorRateLimited, 10*time.Minute)
	if got := long.Until.Sub(clk.Now()); got != 10*time.Minute {
		t.Fatalf("initial rest %v, want 10m", got)
	}
	short := s.Failed(c, modelgateway.ErrorUpstreamHTTP, 0)
	if got := short.Until.Sub(clk.Now()); got != 10*time.Minute {
		t.Fatalf("short failure shortened rest to %v", got)
	}
	if short.By != long.By {
		t.Fatalf("rest reason changed from %q to %q", long.By, short.By)
	}

	clk.advance(10 * time.Minute)
	if _, ok := s.RestOf(c); ok {
		t.Fatal("rest must end at the original deadline")
	}
}

func TestSinkAcrossGroup(t *testing.T) {
	reg, clk := newTestRegistry()
	s := reg.Tenant("tnt_a")
	cs := Candidates(testMembers(), nil)
	s.Failed(cs[0], modelgateway.ErrorRateLimited, 0) // a1 rate limited
	clk.advance(2 * time.Minute)                      // its rest is over, and it stays sunk behind non-sunk candidates across the group
	if got := whos(s.Order(StrategyOrder, "mrr_1", cs, "")); got != "a2,b1,a1" {
		t.Fatalf("sunk order %s, want a2,b1,a1 (Magpie group-wide sink)", got)
	}
	s.Failed(cs[1], modelgateway.ErrorRateLimited, 0) // a2 sinks after a1
	clk.advance(2 * time.Minute)
	if got := whos(s.Order(StrategyOrder, "mrr_1", cs, "")); got != "b1,a1,a2" {
		t.Fatalf("sunk in turn %s, want b1,a1,a2", got)
	}
}

func TestStickyTTLAndCap(t *testing.T) {
	reg, clk := newTestRegistry()
	s := reg.Tenant("tnt_a")
	cs := Candidates(testMembers(), nil)
	h := http.Header{}
	key := SessionKey("ins_1|mrr_1", h, "prefixhash")
	if key == "" || strings.Contains(key, "prefixhash") || len(key) != 64 {
		t.Fatalf("session key %q must be a digest", key)
	}
	h.Set("X-Claude-Code-Session-Id", "SECRET_SESSION")
	hk := SessionKey("ins_1|mrr_1", h, "prefixhash")
	if hk == key || strings.Contains(hk, "SECRET_") {
		t.Fatalf("header session key %q", hk)
	}
	if SessionKey("ins_2|mrr_1", h, "") == hk || SessionKey("x", http.Header{}, "") != "" {
		t.Fatal("session keys are scoped; no session, no key")
	}
	s.Stick(key, cs[2]) // b1 answered
	if got := whos(s.Order(StrategyOrder, "mrr_1", cs, key)); got != "b1,a1,a2" {
		t.Fatalf("sticky order %s", got)
	}
	// resting: not kept
	s.Failed(cs[2], modelgateway.ErrorUpstreamHTTP, 0)
	if got := whos(s.Order(StrategyOrder, "mrr_1", cs, key)); got != "a1,a2,b1" {
		t.Fatalf("resting sticky %s", got)
	}
	s.Served(cs[2])
	clk.advance(10 * time.Minute)
	if got := whos(s.Order(StrategyOrder, "mrr_1", cs, key)); got != "a1,a2,b1" || s.Sticky() != 0 {
		t.Fatalf("expired sticky %s (%d kept)", got, s.Sticky())
	}
	// bounded: at most MaxSticky (3), the one closest to expiring dropped
	for i, k := range []string{"k1", "k2", "k3", "k4"} {
		s.Stick(k, cs[i%3])
		clk.advance(time.Second)
	}
	if s.Sticky() != 3 {
		t.Fatalf("kept %d sticks, want 3", s.Sticky())
	}
	if _, ok := s.stuck("k1"); ok {
		t.Fatal("the oldest stick must be evicted")
	}
}

func TestTenantIsolation(t *testing.T) {
	reg, _ := newTestRegistry()
	a, b := reg.Tenant("tnt_a"), reg.Tenant("tnt_b")
	if a == b || reg.Tenant("tnt_a") != a {
		t.Fatal("one state per tenant")
	}
	cs := Candidates(testMembers(), nil) // the same provider / account IDs in both tenants
	a.Failed(cs[0], modelgateway.ErrorRateLimited, time.Minute)
	key := SessionKey("ins_1|mrr_1", http.Header{}, "h")
	a.Stick(key, cs[2])
	for range 3 {
		a.Order(StrategyWeighted, "mrr_1", cs, "")
	}
	if _, ok := b.RestOf(cs[0]); ok {
		t.Fatal("tenant B must not see tenant A's rest")
	}
	if got := whos(b.Order(StrategyOrder, "mrr_1", cs, key)); got != "a1,a2,b1" {
		t.Fatalf("tenant B order %s must ignore tenant A's rests, sinks and sticks", got)
	}
	if got := whos(b.Order(StrategyWeighted, "mrr_1", cs, "")); got != "a1,a2,b1" {
		t.Fatalf("tenant B weighted round %s must start fresh", got)
	}
	// concurrency is per tenant too
	lim := cs[0]
	lim.Limits.MaxConcurrency = 1
	rel, err := a.acquire(context.Background(), lim)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if !b.ready(lim) || a.ready(lim) {
		t.Fatal("tenant A's busy account must not hold tenant B's")
	}
}

func TestConcurrencyQueue(t *testing.T) {
	reg, _ := newTestRegistry()
	s := reg.Tenant("tnt_a")
	c := Candidates(testMembers(), nil)[0]
	c.Limits.MaxConcurrency = 1
	ctx := context.Background()
	rel, err := s.acquire(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	// a second waits, and goes when the first is done
	done := make(chan error, 1)
	go func() {
		r, err := s.lanes.take(ctx, c.Who(), 1, 0, 0)
		if err == nil {
			r()
		}
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	if s.lanes.busy(c.Who()) != 1 {
		t.Fatal("one out at once")
	}
	rel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// a full lane with QueueWait 50ms turns the next away
	rel, _ = s.acquire(ctx, c)
	if _, err := s.acquire(ctx, c); !errors.Is(err, ErrQueueWait) {
		t.Fatalf("waited out: %v", err)
	}
	rel()
	rel() // released once however often called
	if s.lanes.busy(c.Who()) != 0 {
		t.Fatal("slot given back")
	}
	// a cancelled wait leaves the queue
	rel, _ = s.acquire(ctx, c)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.acquire(cctx, c); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	rel()
}

func TestRPM(t *testing.T) {
	reg, clk := newTestRegistry() // RPMWait 1s
	s := reg.Tenant("tnt_a")
	c := Candidates(testMembers(), nil)[0]
	c.Limits.MaxRPM = 2
	ctx := context.Background()
	for range 2 {
		rel, err := s.acquire(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		rel()
	}
	if s.ready(c) {
		t.Fatal("the minute is full")
	}
	_, err := s.acquire(ctx, c)
	var rpm *RPMError
	if !errors.As(err, &rpm) || rpm.After != rpmSpan {
		t.Fatalf("full minute: %v", err)
	}
	clk.advance(rpmSpan)
	if !s.ready(c) {
		t.Fatal("room again after a minute")
	}
}

func TestDispatchFailover(t *testing.T) {
	refused := modelgateway.NewError(modelgateway.ErrorAuth, http.StatusUnauthorized, nil)
	limited := modelgateway.NewError(modelgateway.ErrorRateLimited, http.StatusTooManyRequests, nil)
	limited.RetryAfter = 3 * time.Minute
	bad := modelgateway.NewError(modelgateway.ErrorBadRequest, http.StatusBadRequest, nil)
	broken := modelgateway.NewError(modelgateway.ErrorUpstreamStream, http.StatusOK, nil)
	type step struct {
		wrote bool
		err   error
	}
	cases := []struct {
		name   string
		budget int
		steps  map[string]step // account → result; missing = success
		tried  string
		last   string
		failed bool
		rested string
	}{
		{name: "first answers", budget: 3, tried: "a1", last: "a1"},
		{
			name: "switch before the first byte", budget: 3, steps: map[string]step{"a1": {err: refused}, "a2": {err: limited}},
			tried: "a1,a2,b1", last: "b1", rested: "a1,a2",
		},
		{
			name: "bounded", budget: 2, steps: map[string]step{"a1": {err: refused}, "a2": {err: limited}},
			tried: "a1,a2", last: "a2", failed: true, rested: "a1,a2",
		},
		{
			name: "no switch after a byte was written", budget: 3, steps: map[string]step{"a1": {wrote: true, err: broken}},
			tried: "a1", last: "a1", failed: true,
		},
		{name: "no switch on a bad request", budget: 3, steps: map[string]step{"a1": {err: bad}}, tried: "a1", last: "a1", failed: true},
		{
			name: "all fail", budget: 5, steps: map[string]step{"a1": {err: refused}, "a2": {err: refused}, "b1": {err: refused}},
			tried: "a1,a2,b1", last: "b1", failed: true, rested: "a1,a2,b1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg, clk := newTestRegistry()
			s := reg.Tenant("tnt_a")
			cs := Candidates(testMembers(), nil)
			var tried []string
			out := s.Dispatch(context.Background(), cs, tc.budget, func(_ context.Context, c Candidate) (bool, error) {
				tried = append(tried, c.AccountID)
				st := tc.steps[c.AccountID]
				return st.wrote, st.err
			})
			if strings.Join(tried, ",") != tc.tried || out.Last.AccountID != tc.last || (out.Err != nil) != tc.failed || out.Tried != len(tried) {
				t.Fatalf("tried %v last %s err %v (%d)", tried, out.Last.AccountID, out.Err, out.Tried)
			}
			var rested []string
			for _, c := range cs {
				if r, ok := s.RestOf(c); ok {
					rested = append(rested, c.AccountID)
					if c.AccountID == "a2" && errors.Is(tc.steps["a2"].err, limited) && r.Until.Sub(clk.Now()) != 3*time.Minute {
						t.Fatalf("Retry-After not honoured: %+v", r)
					}
				}
			}
			if strings.Join(rested, ",") != tc.rested {
				t.Fatalf("rested %v, want %s", rested, tc.rested)
			}
		})
	}
}

func TestDispatchGivesWayAndTurnsAwayBusy(t *testing.T) {
	reg, _ := newTestRegistry()
	s := reg.Tenant("tnt_a")
	cs := Candidates(testMembers(), nil)
	for i := range cs {
		cs[i].Limits.MaxConcurrency = 1
	}
	// a1 is busy: a2, ready, goes first
	rel, err := s.acquire(context.Background(), cs[0])
	if err != nil {
		t.Fatal(err)
	}
	var tried []string
	out := s.Dispatch(context.Background(), cs, 3, func(_ context.Context, c Candidate) (bool, error) {
		tried = append(tried, c.AccountID)
		return false, nil
	})
	if strings.Join(tried, ",") != "a2" || out.Err != nil {
		t.Fatalf("lane mate: %v %v", tried, out.Err)
	}
	// every account busy: each waits out its queue (50ms) and is turned away as rate limited, nothing sent
	one := cs[:1]
	out = s.Dispatch(context.Background(), one, 3, func(context.Context, Candidate) (bool, error) {
		t.Fatal("nothing must be sent")
		return false, nil
	})
	rel()
	if out.Tried != 0 || modelgateway.Classify(out.Err) != modelgateway.ErrorRateLimited {
		t.Fatalf("busy: %+v", out)
	}
	if _, ok := s.RestOf(cs[0]); ok {
		t.Fatal("waiting is not failing: no rest")
	}
}

// TestProtocolScopedRefusal（确认事项 194）：外部 connector 的候选带协议范围时，403 只冷却"成员 × 所收协议"——Messages 上的
// 403 不阻断同一成员上的 Chat / Responses；401 与没有状态码的凭据被拒冷却整个成员；冷却 30 分钟后结束；自有供应商的候选
// （没有协议范围）403 照旧冷却整个账户。
func TestProtocolScopedRefusal(t *testing.T) {
	external := func(p wire.Protocol) Candidate {
		cs := Candidates([]Member{{ProviderID: "mgw_s2a", PluginKey: "sub2api", Protocol: wire.Chat, ConnectionCredential: true}}, nil)
		cs[0].ProtocolScope = p
		return cs[0]
	}
	msgs, chat, resp := external(wire.Anthropic), external(wire.Chat), external(wire.Responses)
	forbidden := modelgateway.NewError(modelgateway.ErrorAuth, http.StatusForbidden, nil)
	unauthorized := modelgateway.NewError(modelgateway.ErrorAuth, http.StatusUnauthorized, nil)
	refuse := func(s *State, c Candidate, err error) {
		t.Helper()
		out := s.Dispatch(context.Background(), []Candidate{c}, 1, func(context.Context, Candidate) (bool, error) { return false, err })
		if modelgateway.Classify(out.Err) != modelgateway.ErrorAuth || out.Tried != 1 {
			t.Fatalf("dispatch %+v", out)
		}
	}
	resting := func(s *State) string {
		var out []string
		for _, c := range []Candidate{msgs, chat, resp} {
			if _, ok := s.RestOf(c); ok {
				out = append(out, string(c.ProtocolScope))
			}
		}
		return strings.Join(out, ",")
	}

	reg, clk := newTestRegistry()
	s := reg.Tenant("tnt_a")
	refuse(s, msgs, forbidden)
	if got := resting(s); got != string(wire.Anthropic) {
		t.Fatalf("403 on messages rests %q", got)
	}
	if r, _ := s.RestOf(msgs); r.Protocol != wire.Anthropic || r.By != "auth" || r.Until.Sub(clk.Now()) != authRest {
		t.Fatalf("rest %+v", r)
	}
	// a Messages request tries the next member first (the refused one stays a last resort); a Chat request does not
	other := Candidates(testMembers(), nil)[2]
	other.Priority = 1
	if got := s.Order(StrategyOrder, "rev", []Candidate{msgs, other}, ""); got[0].ProviderID != "mgw_b" {
		t.Fatalf("messages order %+v", got)
	}
	if got := s.Order(StrategyOrder, "rev", []Candidate{chat, other}, ""); got[0].ProviderID != "mgw_s2a" {
		t.Fatalf("chat order %+v", got)
	}
	// Chat answering says nothing about Messages: its rest stays
	s.Served(chat)
	if got := resting(s); got != string(wire.Anthropic) {
		t.Fatalf("after chat served: %q", got)
	}
	clk.advance(authRest)
	if got := resting(s); got != "" {
		t.Fatalf("rest must end: %q", got)
	}
	// a Messages answer ends its own rest
	refuse(s, msgs, forbidden)
	s.Served(msgs)
	if got := resting(s); got != "" {
		t.Fatalf("served must end the scoped rest: %q", got)
	}

	// 401 is the credential: the whole member rests, whatever the protocol
	refuse(s, chat, unauthorized)
	if got := resting(s); got != "anthropic,chat,responses" {
		t.Fatalf("401 rests %q", got)
	}
	if r, _ := s.RestOf(resp); r.Protocol != "" {
		t.Fatalf("whole-member rest %+v", r)
	}
	clk.advance(authRest)
	if got := resting(s); got != "" {
		t.Fatalf("401 rest must end: %q", got)
	}
	// a refusal without a status (the credential gone before the call) rests the whole member too
	refuse(s, msgs, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil))
	if got := resting(s); got != "anthropic,chat,responses" {
		t.Fatalf("statusless refusal rests %q", got)
	}

	// a native account has no protocol scope: 403 rests the whole account, as before
	reg, _ = newTestRegistry()
	s = reg.Tenant("tnt_a")
	cs := Candidates(testMembers(), nil)
	refuse(s, cs[0], forbidden)
	if r, ok := s.RestOf(cs[0]); !ok || r.Protocol != "" {
		t.Fatalf("native 403 rest %+v %v", r, ok)
	}
}

// TestExternalRestsPerTenant（多租户发布门）：两个租户的外部连接即使 ID、所收协议与推理 Key 都相同（同一外部 Token 配在两个租户），
// 冷却也按"租户 × 成员 × 协议"分开：租户 A 的 Messages 403 不让租户 B 的同一候选冷却；租户 B 的 401 冷却 B 的整个成员，A 的 Chat
// 照常；成功只结束本租户的冷却。
func TestExternalRestsPerTenant(t *testing.T) {
	external := func(p wire.Protocol) Candidate {
		cs := Candidates([]Member{{ProviderID: "mgw_same", PluginKey: "cliproxyapi", Protocol: wire.Anthropic, ConnectionCredential: true}}, nil)
		cs[0].ProtocolScope = p
		return cs[0]
	}
	msgs, chat := external(wire.Anthropic), external(wire.Chat)
	refuse := func(s *State, c Candidate, status int) {
		t.Helper()
		s.Dispatch(context.Background(), []Candidate{c}, 1, func(context.Context, Candidate) (bool, error) {
			return false, modelgateway.NewError(modelgateway.ErrorAuth, status, nil)
		})
	}
	resting := func(s *State, c Candidate) bool {
		_, ok := s.RestOf(c)
		return ok
	}
	reg, _ := newTestRegistry()
	a, b := reg.Tenant("tnt_a"), reg.Tenant("tnt_b")
	refuse(a, msgs, http.StatusForbidden)
	if !resting(a, msgs) || resting(a, chat) || resting(b, msgs) || resting(b, chat) {
		t.Fatal("tenant A's 403 on messages must rest tenant A's messages only")
	}
	refuse(b, chat, http.StatusUnauthorized)
	if !resting(b, msgs) || !resting(b, chat) || resting(a, chat) {
		t.Fatal("tenant B's 401 must rest tenant B's whole member only")
	}
	a.Served(msgs)
	if resting(a, msgs) || !resting(b, msgs) {
		t.Fatal("tenant A's answer must end tenant A's rest only")
	}
}
