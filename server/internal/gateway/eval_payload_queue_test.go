package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/opengent7/opengent/server/internal/domain"
)

type funcEvalPayloadSink func(ctx context.Context, ev EvalTrialPayloadEvent) (bool, error)

func (f funcEvalPayloadSink) RecordEvalTrialPayload(ctx context.Context, ev EvalTrialPayloadEvent) (bool, error) {
	return f(ctx, ev)
}

type evalCaptureRouteWrapper struct {
	ModelRouteResolver
	d129 domain.EffectiveModelGatewayD129
}

func (w evalCaptureRouteWrapper) ResolveModelRoute(ctx context.Context, caller Upstream, model string) (ModelRoute, error) {
	rt, err := w.ModelRouteResolver.ResolveModelRoute(ctx, caller, model)
	if err != nil {
		return rt, err
	}
	rt.D129 = w.d129
	return rt, nil
}

func sampleEvalPayloadEvent(reqID, reqBody, respBody string) EvalTrialPayloadEvent {
	return EvalTrialPayloadEvent{
		TenantID:                   "tnt_eval_q",
		SuiteID:                    "evs_1",
		RunID:                      "evr_1",
		TrialID:                    "evt_1",
		RequestID:                  reqID,
		CallerKind:                 domain.LLMCallerInstance,
		RequestBody:                reqBody,
		ResponseBody:               respBody,
		PlatformBodyCaptureEpoch:   11,
		TenantEvalBodyCaptureEpoch: 22,
		SuiteCaptureEpoch:          33,
		MaxBytes:                   16384,
		RetentionDays:              7,
		OccurredAt:                 time.Now().UTC(),
	}
}

func TestAsyncEvalPayloadQueueDetachedContextAndGracefulDrain(t *testing.T) {
	t.Parallel()

	metrics := NewModelGatewayMetrics(nil)
	reg := prometheus.NewRegistry()
	if err := metrics.Register(reg); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var (
		mu       sync.Mutex
		gotEvent EvalTrialPayloadEvent
		hadDead  bool
		ctxErr   error
	)

	q := NewAsyncEvalPayloadQueue(AsyncEvalPayloadQueueOptions{
		Sink: funcEvalPayloadSink(func(ctx context.Context, ev EvalTrialPayloadEvent) (bool, error) {
			close(started)
			<-release
			mu.Lock()
			gotEvent = ev
			_, hadDead = ctx.Deadline()
			ctxErr = ctx.Err()
			mu.Unlock()
			return true, nil
		}),
		Metrics:      metrics,
		Capacity:     4,
		Workers:      1,
		WriteTimeout: 2 * time.Second,
	})

	// Simulate an HTTP client that already disconnected right after response EOF.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	cancelReq()

	ev := sampleEvalPayloadEvent("req_detached", "prompt-text", "response-text")
	ok, err := q.RecordEvalTrialPayload(reqCtx, ev)
	if err != nil || !ok {
		t.Fatalf("RecordEvalTrialPayload = (%v, %v), want (true, nil)", ok, err)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not pick up event")
	}

	closeDone := make(chan error, 1)
	go func() {
		drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		closeDone <- q.Close(drainCtx)
	}()

	// Close must wait for the in-flight item to finish draining.
	select {
	case err := <-closeDone:
		t.Fatalf("Close returned early before drain finished: %v", err)
	case <-time.After(40 * time.Millisecond):
	}

	close(release)
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not finish after releasing worker")
	}

	mu.Lock()
	defer mu.Unlock()
	if ctxErr != nil {
		t.Fatalf("worker context inherited client cancellation: %v", ctxErr)
	}
	if !hadDead {
		t.Fatal("worker context missing bounded writeTimeout deadline")
	}
	if gotEvent.PlatformBodyCaptureEpoch != 11 || gotEvent.TenantEvalBodyCaptureEpoch != 22 || gotEvent.SuiteCaptureEpoch != 33 {
		t.Fatalf("epochs altered across async queue: %+v", gotEvent)
	}
	st := q.Stats()
	if st.Enqueued != 1 || st.Persisted != 1 || st.QueuedItems != 0 || st.QueuedBytes != 0 {
		t.Fatalf("unexpected stats after drain: %+v", st)
	}
	if v := testutil.ToFloat64(metrics.evalPayloadEvents.WithLabelValues(evalPayloadOutcomeEnqueued)); v != 1 {
		t.Fatalf("metric enqueued = %v, want 1", v)
	}
	if v := testutil.ToFloat64(metrics.evalPayloadEvents.WithLabelValues(evalPayloadOutcomePersisted)); v != 1 {
		t.Fatalf("metric persisted = %v, want 1", v)
	}
	if v := testutil.ToFloat64(metrics.evalPayloadQueueDepth); v != 0 {
		t.Fatalf("metric queue_depth = %v, want 0", v)
	}
	if v := testutil.ToFloat64(metrics.evalPayloadQueueBytes); v != 0 {
		t.Fatalf("metric queue_bytes = %v, want 0", v)
	}
}

func TestAsyncEvalPayloadQueueBackpressureItemAndByteCaps(t *testing.T) {
	t.Parallel()

	t.Run("item capacity drops non-blockingly without logging body", func(t *testing.T) {
		t.Parallel()
		metrics := NewModelGatewayMetrics(nil)
		logs := &syncBuffer{}
		logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

		workerBusy := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int64

		q := NewAsyncEvalPayloadQueue(AsyncEvalPayloadQueueOptions{
			Sink: funcEvalPayloadSink(func(context.Context, EvalTrialPayloadEvent) (bool, error) {
				if calls.Add(1) == 1 {
					close(workerBusy)
				}
				<-release
				return true, nil
			}),
			Metrics:  metrics,
			Logger:   logger,
			Capacity: 2,
			Workers:  1,
		})

		// Event 1 occupies the sole worker.
		if !q.Enqueue(sampleEvalPayloadEvent("req_1", "body-1", "resp-1")) {
			t.Fatal("req_1 should enqueue")
		}
		<-workerBusy

		// Events 2 and 3 fill the 2-slot buffer.
		if !q.Enqueue(sampleEvalPayloadEvent("req_2", "body-2", "resp-2")) {
			t.Fatal("req_2 should enqueue")
		}
		if !q.Enqueue(sampleEvalPayloadEvent("req_3", "body-3", "resp-3")) {
			t.Fatal("req_3 should enqueue")
		}
		if v := testutil.ToFloat64(metrics.evalPayloadQueueDepth); v != 2 {
			t.Fatalf("queue_depth = %v, want 2", v)
		}

		// Event 4 must drop immediately (fail-closed, never block inference) and never log body plaintext.
		if q.Enqueue(sampleEvalPayloadEvent("req_4", "SUPER_SECRET_BODY_DO_NOT_LOG", "RESP_SECRET_DO_NOT_LOG")) {
			t.Fatal("req_4 should have been dropped because queue is full")
		}
		if v := testutil.ToFloat64(metrics.evalPayloadEvents.WithLabelValues(evalPayloadOutcomeDroppedFull)); v != 1 {
			t.Fatalf("dropped_full metric = %v, want 1", v)
		}
		if out := logs.String(); strings.Contains(out, "SUPER_SECRET_BODY") || strings.Contains(out, "RESP_SECRET") {
			t.Fatalf("drop warning leaked payload body:\n%s", out)
		}

		close(release)
		if err := q.Close(context.Background()); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
		st := q.Stats()
		if st.Enqueued != 3 || st.Persisted != 3 || st.DroppedFull != 1 || st.QueuedItems != 0 || st.QueuedBytes != 0 {
			t.Fatalf("unexpected stats: %+v", st)
		}
	})

	t.Run("byte cap rejects events exceeding MaxBytes", func(t *testing.T) {
		t.Parallel()
		workerBusy := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int64

		q := NewAsyncEvalPayloadQueue(AsyncEvalPayloadQueueOptions{
			Sink: funcEvalPayloadSink(func(context.Context, EvalTrialPayloadEvent) (bool, error) {
				if calls.Add(1) == 1 {
					close(workerBusy)
				}
				<-release
				return true, nil
			}),
			Capacity: 10,
			MaxBytes: 32,
			Workers:  1,
		})

		// Event 1 occupies worker (10 bytes, immediately dequeued).
		if !q.Enqueue(sampleEvalPayloadEvent("req_b1", "12345", "67890")) {
			t.Fatal("req_b1 should enqueue")
		}
		<-workerBusy

		// Event 2 buffers 20 bytes (<= 32).
		if !q.Enqueue(sampleEvalPayloadEvent("req_b2", "1234567890", "1234567890")) {
			t.Fatal("req_b2 should enqueue")
		}
		// Event 3 adds 20 bytes -> 40 > 32, must drop even though item count (1) < capacity (10).
		if q.Enqueue(sampleEvalPayloadEvent("req_b3", "1234567890", "1234567890")) {
			t.Fatal("req_b3 should drop due to MaxBytes cap")
		}
		// Event 4 adds 12 bytes -> 32 <= 32, fits!
		if !q.Enqueue(sampleEvalPayloadEvent("req_b4", "123456", "789012")) {
			t.Fatal("req_b4 should fit within exact MaxBytes cap")
		}

		close(release)
		if err := q.Close(context.Background()); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
		st := q.Stats()
		if st.Enqueued != 3 || st.Persisted != 3 || st.DroppedFull != 1 || st.QueuedBytes != 0 {
			t.Fatalf("unexpected byte-cap stats: %+v", st)
		}
	})
}

func TestAsyncEvalPayloadQueueEpochFencingAndVirtualKeyExclusion(t *testing.T) {
	t.Parallel()

	metrics := NewModelGatewayMetrics(nil)
	var sinkCalls atomic.Int64
	q := NewAsyncEvalPayloadQueue(AsyncEvalPayloadQueueOptions{
		Sink: funcEvalPayloadSink(func(_ context.Context, ev EvalTrialPayloadEvent) (bool, error) {
			sinkCalls.Add(1)
			// Simulate D-142/D-144 epoch fence: suite capture was turned off while queued.
			if ev.SuiteCaptureEpoch == 1 {
				return false, nil
			}
			return true, nil
		}),
		Metrics:  metrics,
		Capacity: 4,
		Workers:  1,
	})

	// Virtual key caller MUST be rejected before touching queue or spawning workers.
	vkEv := sampleEvalPayloadEvent("req_vk", "prompt", "resp")
	vkEv.CallerKind = domain.LLMCallerVirtualKey
	if q.Enqueue(vkEv) {
		t.Fatal("virtual key event must never be enqueued into Eval payload queue")
	}
	if sinkCalls.Load() != 0 {
		t.Fatalf("sink called %d times for virtual key", sinkCalls.Load())
	}

	// Enqueue one stale-epoch event (fenced) and one current-epoch event (persisted).
	stale := sampleEvalPayloadEvent("req_stale", "prompt", "resp")
	stale.SuiteCaptureEpoch = 1
	fresh := sampleEvalPayloadEvent("req_fresh", "prompt", "resp")
	fresh.SuiteCaptureEpoch = 2
	if !q.Enqueue(stale) || !q.Enqueue(fresh) {
		t.Fatal("eligible instance events should enqueue")
	}

	if err := q.Close(context.Background()); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	st := q.Stats()
	if st.Enqueued != 2 || st.Fenced != 1 || st.Persisted != 1 || st.Errors != 0 {
		t.Fatalf("unexpected fencing stats: %+v", st)
	}
	if v := testutil.ToFloat64(metrics.evalPayloadEvents.WithLabelValues(evalPayloadOutcomeFenced)); v != 1 {
		t.Fatalf("fenced metric = %v, want 1", v)
	}
	if v := testutil.ToFloat64(metrics.evalPayloadEvents.WithLabelValues(evalPayloadOutcomePersisted)); v != 1 {
		t.Fatalf("persisted metric = %v, want 1", v)
	}
}

func TestAsyncEvalPayloadQueueCloseTimeoutAndLazyStart(t *testing.T) {
	t.Parallel()

	// Unused queue closes immediately with zero workers started.
	unused := NewAsyncEvalPayloadQueue(AsyncEvalPayloadQueueOptions{
		Sink: funcEvalPayloadSink(func(context.Context, EvalTrialPayloadEvent) (bool, error) {
			t.Error("unused queue sink should not be called")
			return true, nil
		}),
	})
	if err := unused.Close(context.Background()); err != nil {
		t.Fatalf("unused Close error: %v", err)
	}
	if unused.Enqueue(sampleEvalPayloadEvent("after_close", "a", "b")) {
		t.Fatal("Enqueue after Close must return false")
	}

	// Active worker blocked on slow sink: Close(shortCtx) must cancel worker ctx and return DeadlineExceeded.
	inSink := make(chan struct{})
	sinkCanceled := make(chan struct{})
	var sinkCalls atomic.Int64
	q := NewAsyncEvalPayloadQueue(AsyncEvalPayloadQueueOptions{
		Sink: funcEvalPayloadSink(func(ctx context.Context, _ EvalTrialPayloadEvent) (bool, error) {
			n := sinkCalls.Add(1)
			if n == 1 {
				close(inSink)
			}
			<-ctx.Done()
			if n == 1 {
				close(sinkCanceled)
			}
			return false, ctx.Err()
		}),
		Capacity:     4,
		Workers:      1,
		WriteTimeout: 10 * time.Second,
	})

	if !q.Enqueue(sampleEvalPayloadEvent("req_slow_1", "a", "b")) {
		t.Fatal("req_slow_1 should enqueue")
	}
	<-inSink
	// Buffer 2 more events behind the stuck worker.
	if !q.Enqueue(sampleEvalPayloadEvent("req_slow_2", "a", "b")) || !q.Enqueue(sampleEvalPayloadEvent("req_slow_3", "a", "b")) {
		t.Fatal("buffered events should enqueue")
	}

	shortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := q.Close(shortCtx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close err = %v, want DeadlineExceeded", err)
	}
	select {
	case <-sinkCanceled:
	case <-time.After(time.Second):
		t.Fatal("Close timeout did not cancel in-flight worker context")
	}
	// Wait for worker teardown via second idempotent Close call.
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer waitCancel()
	if err := q.Close(waitCtx); err != nil {
		t.Fatalf("second Close after cancellation failed: %v", err)
	}
	if sinkCalls.Load() != 1 {
		t.Fatalf("sink calls = %d, want 1 (buffered items after deadline must be discarded without calling DB)", sinkCalls.Load())
	}
	st := q.Stats()
	if st.DroppedClosed < 2 {
		t.Fatalf("expected >= 2 dropped_closed items from canceled buffer, got %+v", st)
	}
}

func TestAsyncEvalPayloadQueueConcurrentRaceAndErrorNoBodyLeak(t *testing.T) {
	t.Parallel()

	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	metrics := NewModelGatewayMetrics(nil)

	var seq atomic.Int64
	q := NewAsyncEvalPayloadQueue(AsyncEvalPayloadQueueOptions{
		Sink: funcEvalPayloadSink(func(_ context.Context, _ EvalTrialPayloadEvent) (bool, error) {
			switch seq.Add(1) % 3 {
			case 0:
				return false, errors.New("simulated db error")
			case 1:
				return false, nil
			default:
				return true, nil
			}
		}),
		Metrics:  metrics,
		Logger:   logger,
		Capacity: 16,
		Workers:  4,
	})

	var producers sync.WaitGroup
	for g := range 8 {
		producers.Add(1)
		go func(id int) {
			defer producers.Done()
			for i := range 25 {
				q.Enqueue(sampleEvalPayloadEvent(
					fmt.Sprintf("req_%d_%d", id, i),
					"NEVER_LOG_PROMPT_TOKEN_XYZ",
					"NEVER_LOG_RESP_TOKEN_ABC",
				))
			}
		}(g)
	}

	// Close mid-stream to exercise Enqueue vs Close synchronization under -race.
	time.Sleep(2 * time.Millisecond)
	closeErr := q.Close(context.Background())
	producers.Wait()
	if closeErr != nil {
		t.Fatalf("Close failed: %v", closeErr)
	}

	st := q.Stats()
	if st.QueuedItems != 0 || st.QueuedBytes != 0 {
		t.Fatalf("queue not empty after Close: %+v", st)
	}
	if handled := st.Persisted + st.Fenced + st.Errors; handled != st.Enqueued {
		t.Fatalf("enqueued (%d) != persisted+fenced+errors (%d); stats=%+v", st.Enqueued, handled, st)
	}
	if out := logs.String(); strings.Contains(out, "NEVER_LOG_PROMPT") || strings.Contains(out, "NEVER_LOG_RESP") {
		t.Fatalf("error/drop logs leaked payload plaintext:\n%s", out)
	}
}

func TestModelGatewayAsyncEvalCaptureNonBlockingAndPreservesEpochs(t *testing.T) {
	t.Parallel()

	e, _, _ := attemptEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"reply with sk-ant-secret1234567890"}],"usage":{"input_tokens":5,"output_tokens":3}}`)
	})

	// Configure D-129/D-144 3-level capture epochs on route + ephemeral eval lease.
	e.proxy.ModelGateway.Routes = evalCaptureRouteWrapper{
		ModelRouteResolver: e.proxy.ModelGateway.Routes,
		d129: domain.EffectiveModelGatewayD129{
			EvalBodyCapture:            true,
			BodyCaptureMaxBytes:        4096,
			BodyCaptureRetentionDays:   7,
			PlatformBodyCaptureEpoch:   7,
			TenantEvalBodyCaptureEpoch: 9,
		},
	}

	e.proxy.ModelGateway.EphemeralLeases = &staticLeaseResolver{
		lease: &EphemeralLeaseBinding{
			OwnerKind:        domain.EphemeralOwnerAgentEval,
			OwnerRefID:       "evt_async_1",
			SuiteID:          "evs_async_1",
			RunID:            "evr_async_1",
			TrialID:          "evt_async_1",
			CaptureEnabled:   true,
			EvalCaptureEpoch: 13,
		},
	}

	sinkStarted := make(chan struct{})
	releaseSink := make(chan struct{})
	var (
		mu       sync.Mutex
		captured EvalTrialPayloadEvent
	)
	q := NewAsyncEvalPayloadQueue(AsyncEvalPayloadQueueOptions{
		Sink: funcEvalPayloadSink(func(_ context.Context, ev EvalTrialPayloadEvent) (bool, error) {
			close(sinkStarted)
			<-releaseSink
			mu.Lock()
			captured = ev
			mu.Unlock()
			return true, nil
		}),
		Capacity: 4,
		Workers:  1,
	})
	e.proxy.ModelGateway.EvalPayloads = q

	// Send /m/ request: HTTP response MUST finish while the async DB sink is STILL blocked!
	reqBody := `{"model":"claude-slug","max_tokens":16,"messages":[{"role":"user","content":"prompt with sk-proj-secret1234567890"}]}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		e.srv.URL+"/m/anthropic/v1/messages", strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, string(body))
	}

	// Wait until worker is inside the blocked sink — proves response returned BEFORE DB persistence completed!
	select {
	case <-sinkStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("async eval payload worker never started")
	}

	close(releaseSink)
	drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := e.proxy.Close(drainCtx); err != nil {
		t.Fatalf("proxy.Close drain failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if captured.TrialID != "evt_async_1" || captured.SuiteID != "evs_async_1" || captured.CallerKind != domain.LLMCallerInstance {
		t.Fatalf("unexpected captured attribution: %+v", captured)
	}
	if captured.PlatformBodyCaptureEpoch != 7 || captured.TenantEvalBodyCaptureEpoch != 9 || captured.SuiteCaptureEpoch != 13 {
		t.Fatalf("epochs not preserved: %+v", captured)
	}
	if strings.Contains(captured.RequestBody, "sk-proj-secret1234567890") || strings.Contains(captured.ResponseBody, "sk-ant-secret1234567890") {
		t.Fatalf("scrubbed previews still contain raw secrets: req=%q resp=%q", captured.RequestBody, captured.ResponseBody)
	}
	if !strings.Contains(captured.RequestBody, domain.RedactedMarker) || !strings.Contains(captured.ResponseBody, domain.RedactedMarker) {
		t.Fatalf("scrubbed previews corrupted after handler defer clear(): req=%q resp=%q", captured.RequestBody, captured.ResponseBody)
	}
}
