package gateway

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// fakeAttempts records the attempts the gateway persists; startErr fails the start of attempt number failAt
// (every attempt when failAt is 0).
type fakeAttempts struct {
	mu       sync.Mutex
	started  []ModelAttempt
	finished []ModelAttemptResult
	startErr error
	failAt   int
	n        int
}

func (f *fakeAttempts) StartAttempt(ctx context.Context, a ModelAttempt) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if f.startErr != nil && (f.failAt == 0 || f.failAt == f.n) {
		return f.startErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.started = append(f.started, a)
	return nil
}

func (f *fakeAttempts) FinishAttempt(ctx context.Context, r ModelAttemptResult) error {
	if ctx.Err() != nil {
		return ctx.Err() // the terminal write must not follow the request's cancellation
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished = append(f.finished, r)
	return nil
}

func (f *fakeAttempts) snapshot() ([]ModelAttempt, []ModelAttemptResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ModelAttempt(nil), f.started...), append([]ModelAttemptResult(nil), f.finished...)
}

// attemptEnv is a model gateway over handler as the upstream of both accounts (the account is told by the key).
func attemptEnv(t *testing.T, handler http.HandlerFunc) (*credEnv, *fakeAttempts, *fakeUsageSink) {
	t.Helper()
	up := httptest.NewServer(handler)
	t.Cleanup(up.Close)
	e := newCredEnv(t, up, false)
	base, _ := url.Parse(up.URL)
	routes := &fakeRoutes{base: base, protocol: wire.Anthropic, tenant: "tnt_x", project: "prj_x", keys: map[string]string{"mga_a": mgKeyA, "mga_b": mgKeyB}}
	attempts := &fakeAttempts{}
	e.proxy.ModelGateway = &ModelGateway{
		Routes:   routes,
		Plugins:  map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry: route.NewRegistry(route.Options{}),
		Attempts: attempts,
	}
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 8)}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}
	return e, attempts, sink
}

func sseFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestModelGatewayPersistsAttemptsAcrossFailover：每次发往上游之前先写一条尝试记录；首字节之前切换到第二个账户是同一
// request_id 下的第二条尝试（attempt_no 2），第一条在第二条开始之前写为 failed（上游 429）；最后一条的终态随请求终态事件
// 提交，事件的 attempt_id 指向它。记录中没有正文与 Key。
func TestModelGatewayPersistsAttemptsAcrossFailover(t *testing.T) {
	e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, map[string]bool{mgKeyA: true})
	attempts := &fakeAttempts{}
	e.proxy.ModelGateway.Attempts = attempts
	status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, raw)
	}
	<-seen
	<-seen
	ev := nextEvent(t, sink)
	started, finished := attempts.snapshot()
	if len(started) != 2 || len(finished) != 1 {
		t.Fatalf("started %+v finished %+v", started, finished)
	}
	a, b := started[0], started[1]
	if a.RequestID != ev.RequestID || b.RequestID != ev.RequestID || a.AttemptID == b.AttemptID ||
		a.AttemptNo != 1 || b.AttemptNo != 2 || a.AccountID != "mga_a" || b.AccountID != "mga_b" ||
		a.ProviderID != "mgw_1" || a.RouteGroupID != "mrg_1" || a.RevisionID != "mrr_1" || a.RequestedModel != "claude-slug" ||
		a.TenantID != "tnt_x" || a.ProjectID != "prj_x" || a.UserID != "usr_x" || a.InstanceID != e.instance || a.TargetScope != "platform" {
		t.Fatalf("attempts %+v / %+v (request %s)", a, b, ev.RequestID)
	}
	if f := finished[0]; f.AttemptID != a.AttemptID || f.Status != "failed" || f.ErrorClass != "upstream_http" ||
		f.StatusCode != http.StatusTooManyRequests || f.Wrote || f.RequestID != ev.RequestID {
		t.Fatalf("first attempt finished %+v", f)
	}
	fin := ev.FinalAttempt
	if fin == nil || fin.AttemptID != b.AttemptID || fin.Status != "succeeded" || fin.ErrorClass != "none" ||
		fin.StatusCode != http.StatusOK || !fin.Wrote || ev.AccountID != "mga_b" {
		t.Fatalf("final attempt %+v in event %+v", fin, ev)
	}
	assertNoLeak(t, e, started, finished, ev, *fin)
}

// TestModelGatewayAttemptAfterTheFirstByte：上游写出首字节之后中断时不再切换（不重放），只有一条尝试，终态为
// failed / upstream_stream 且 wrote。
func TestModelGatewayAttemptAfterTheFirstByte(t *testing.T) {
	fixture := sseFixture(t)
	var mu sync.Mutex
	var keys []string
	e, attempts, sink := attemptEnv(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("X-Api-Key"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(fixture[:len(fixture)/3])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler) // cut the stream mid-way
	})
	status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK || !strings.Contains(raw, "message_start") {
		t.Fatalf("status %d: %s", status, raw)
	}
	ev := nextEvent(t, sink)
	started, finished := attempts.snapshot()
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 1 || len(started) != 1 || len(finished) != 0 {
		t.Fatalf("upstream calls %d, attempts started %d finished separately %d", len(keys), len(started), len(finished))
	}
	fin := ev.FinalAttempt
	if fin == nil || fin.AttemptID != started[0].AttemptID || fin.Status != "failed" || fin.ErrorClass != "upstream_stream" ||
		!fin.Wrote || ev.Status != "failed" || ev.ErrorClass != "upstream_stream" {
		t.Fatalf("final attempt %+v, event %+v", fin, ev)
	}
}

// TestModelGatewayAttemptClientAborted：客户端在流中途断开时尝试记为 aborted / client_aborted（终态写入脱离请求取消）。
func TestModelGatewayAttemptClientAborted(t *testing.T) {
	fixture := sseFixture(t)
	e, attempts, sink := attemptEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(fixture[:len(fixture)/3])
		w.(http.Flusher).Flush()
		<-r.Context().Done() // hold the stream open until the gateway gives up on it
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/m/anthropic/v1/messages", strings.NewReader(mgPrompt))
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = resp.Body.Close()
	ev := nextEvent(t, sink)
	started, _ := attempts.snapshot()
	fin := ev.FinalAttempt
	if len(started) != 1 || fin == nil || fin.AttemptID != started[0].AttemptID || fin.Status != "aborted" ||
		fin.ErrorClass != "client_aborted" || !fin.Wrote || ev.Status != "aborted" {
		t.Fatalf("final attempt %+v, event %+v", fin, ev)
	}
}

// TestModelGatewayRefusesWithoutPersistedAttempt：尝试记录写不进去时不调用上游，请求以 503 结束（调用前持久）；第二条
// 尝试写不进去时同样停止切换，第一条照常写为终态，账本归属最后一个真正调用过的账户。
func TestModelGatewayRefusesWithoutPersistedAttempt(t *testing.T) {
	t.Run("first attempt", func(t *testing.T) {
		e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, nil)
		attempts := &fakeAttempts{startErr: errors.New("database unavailable")}
		e.proxy.ModelGateway.Attempts = attempts
		status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
		if status != http.StatusServiceUnavailable || !strings.Contains(raw, "UNAVAILABLE") {
			t.Fatalf("status %d: %s", status, raw)
		}
		select {
		case s := <-seen:
			t.Fatalf("the upstream was called without a persisted attempt: %+v", s)
		default:
		}
		ev := nextEvent(t, sink)
		if ev.Status != "failed" || ev.ErrorClass != "internal" || ev.StatusCode != http.StatusServiceUnavailable ||
			ev.FinalAttempt != nil || ev.AccountID != "" || ev.ProviderID != "" {
			t.Fatalf("event %+v", ev)
		}
		if started, finished := attempts.snapshot(); len(started) != 0 || len(finished) != 0 {
			t.Fatalf("attempts %+v %+v", started, finished)
		}
	})
	t.Run("after a failover", func(t *testing.T) {
		e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, map[string]bool{mgKeyA: true})
		attempts := &fakeAttempts{startErr: errors.New("database unavailable"), failAt: 2}
		e.proxy.ModelGateway.Attempts = attempts
		status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("status %d: %s", status, raw)
		}
		if s := <-seen; s.key != mgKeyA {
			t.Fatalf("first call %+v", s)
		}
		select {
		case s := <-seen:
			t.Fatalf("the second account was called without a persisted attempt: %+v", s)
		default:
		}
		ev := nextEvent(t, sink)
		started, finished := attempts.snapshot()
		if len(started) != 1 || len(finished) != 1 || finished[0].AttemptID != started[0].AttemptID || finished[0].Status != "failed" {
			t.Fatalf("attempts %+v %+v", started, finished)
		}
		if ev.StatusCode != http.StatusServiceUnavailable || ev.AccountID != "mga_a" || ev.FinalAttempt != nil {
			t.Fatalf("event %+v", ev)
		}
	})
}

// TestModelGatewayFinishesAttemptWithoutEvent：终态事件没有写入时，最后一条尝试单独写为终态（不留 dispatching）。
func TestModelGatewayFinishesAttemptWithoutEvent(t *testing.T) {
	e, _, _, sink := newModelGatewayEnv(t, wire.Anthropic, nil)
	sink.err = errors.New("ledger unavailable")
	attempts := &fakeAttempts{}
	e.proxy.ModelGateway.Attempts = attempts
	if status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, raw)
	}
	nextEvent(t, sink)
	deadline := time.Now().Add(5 * time.Second)
	for {
		started, finished := attempts.snapshot()
		if len(finished) == 1 {
			if finished[0].AttemptID != started[0].AttemptID || finished[0].Status != "succeeded" {
				t.Fatalf("finished %+v", finished[0])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the last attempt was left dispatching")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// usageThenFail is the native plugin, except that account A's upstream accepts the call, reports usage and then
// fails before anything reaches the client (a switchable failure that consumed tokens).
type usageThenFail struct{ modelgateway.Plugin }

func (p usageThenFail) Call(ctx context.Context, req modelgateway.CallRequest, w http.ResponseWriter) (modelgateway.CallResult, error) {
	if req.Upstream.Credential.Value == mgKeyA {
		res := modelgateway.CallResult{StatusCode: http.StatusBadGateway}
		res.Usage.Input, res.Usage.Output, res.Usage.CacheRead, res.Usage.Served = 120, 2, 30, "claude-backend-5"
		return res, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, http.StatusBadGateway, nil)
	}
	return p.Plugin.Call(ctx, req, w)
}

// TestModelGatewayAttemptUsageOnFailover：首字节之前失败、被替换的尝试带上它自己的用量与价格（写一条尝试用量事件），最后一条
// 尝试不带（它的用量在终态事件上），同一次尝试的 Token 不会记两次；没有报告用量的被替换尝试为 unknown（不是 0）。
func TestModelGatewayAttemptUsageOnFailover(t *testing.T) {
	e, attempts, sink := attemptEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(sseFixture(t))
	})
	g := e.proxy.ModelGateway
	g.Plugins[native.PluginKey] = usageThenFail{g.Plugins[native.PluginKey]}
	price := &ModelPriceSnapshot{CatalogEntryID: "mce_1", Price: domain.ModelPrice{Currency: "USD", InputPerMTok: "3", OutputPerMTok: "15"}}
	g.Routes.(*fakeRoutes).price = price
	status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, raw)
	}
	ev := nextEvent(t, sink)
	started, finished := attempts.snapshot()
	if len(started) != 2 || len(finished) != 1 {
		t.Fatalf("started %+v finished %+v", started, finished)
	}
	u := finished[0].Usage
	if finished[0].AttemptID != started[0].AttemptID || u == nil || u.UsageStatus != domain.LLMUsagePartial ||
		u.InputTokens != 120 || u.OutputTokens != 2 || u.CacheReadTokens != 30 || u.ServedModel != "claude-backend-5" || u.Price != price {
		t.Fatalf("superseded attempt %+v usage %+v", finished[0], u)
	}
	if ev.FinalAttempt == nil || ev.FinalAttempt.AttemptID != started[1].AttemptID || ev.FinalAttempt.Usage != nil {
		t.Fatalf("final attempt %+v", ev.FinalAttempt)
	}
	// the terminal event carries the final attempt's usage only, priced with the same member's price
	if ev.UsageStatus != domain.LLMUsageComplete || ev.InputTokens == 120 || ev.Price != price {
		t.Fatalf("terminal event usage %+v", ev)
	}

	// a superseded attempt that reported nothing (an upstream 429) is unknown, never 0
	e2, _, seen, sink2 := newModelGatewayEnv(t, wire.Anthropic, map[string]bool{mgKeyA: true})
	attempts2 := &fakeAttempts{}
	e2.proxy.ModelGateway.Attempts = attempts2
	if status, raw := mgPost(t, e2, "/m/anthropic/v1/messages", mgPrompt); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, raw)
	}
	<-seen
	<-seen
	ev2 := nextEvent(t, sink2)
	_, finished2 := attempts2.snapshot()
	if len(finished2) != 1 || finished2[0].Usage == nil || finished2[0].Usage.UsageStatus != domain.LLMUsageUnknown ||
		finished2[0].Usage.InputTokens != 0 || ev2.FinalAttempt == nil || ev2.FinalAttempt.Usage != nil {
		t.Fatalf("superseded 429 attempt %+v, final %+v", finished2, ev2.FinalAttempt)
	}
	assertNoLeak(t, e, started, finished, ev)
}
