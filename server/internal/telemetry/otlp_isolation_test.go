package telemetry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func makeTestEvents(tenantID string, startIdx, count int) []LLMSpanEvent {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	out := make([]LLMSpanEvent, count)
	for i := range count {
		out[i] = LLMSpanEvent{
			RequestID:      fmt.Sprintf("lrq_%s_%d", tenantID, startIdx+i),
			TenantID:       tenantID,
			ProjectID:      "prj_1",
			RequestedModel: "gpt-5.2",
			ClientProtocol: "openai",
			Status:         "ok",
			StatusCode:     200,
			LatencyMS:      100,
			InputTokens:    10,
			OutputTokens:   5,
			OccurredAt:     base.Add(time.Duration(startIdx+i) * time.Millisecond),
		}
	}
	return out
}

func TestTargetQueueBoundaryMatrix(t *testing.T) {
	t.Parallel()

	t.Run("empty_and_zero_enqueue", func(t *testing.T) {
		var q targetQueue
		_, _, _, ok := q.popBatch(64)
		require.False(t, ok)
		require.Equal(t, 0, q.enqueue(Target{Endpoint: "https://a.example"}, nil, 0, 10))
		_, _, _, ok = q.popBatch(64)
		require.False(t, ok)
	})

	t.Run("capacity_boundaries_and_partial_drop", func(t *testing.T) {
		var q targetQueue
		tgt := Target{ID: "exp_1", Endpoint: "https://a.example", ExportTraces: true}
		require.Equal(t, 0, q.enqueue(tgt, makeTestEvents("t1", 0, 6), 1, 10))
		require.Equal(t, 6, q.queuedEvents)
		require.Equal(t, 3, q.enqueue(tgt, makeTestEvents("t1", 6, 7), 1, 10))
		require.Equal(t, 10, q.queuedEvents)
		require.Equal(t, 5, q.enqueue(tgt, makeTestEvents("t1", 13, 5), 1, 10))
		require.Equal(t, 10, q.queuedEvents)

		gotTgt, gotEvs, gotEpoch, ok := q.popBatch(64)
		require.True(t, ok)
		require.Equal(t, tgt, gotTgt)
		require.Equal(t, uint64(1), gotEpoch)
		require.Len(t, gotEvs, 10)
		for i := range 10 {
			require.Equal(t, fmt.Sprintf("lrq_t1_%d", i), gotEvs[i].RequestID)
		}
		require.Equal(t, 0, q.queuedEvents)
		_, _, _, ok = q.popBatch(64)
		require.False(t, ok)
	})

	t.Run("oversized_split_and_coalesce_up_to_batch_size", func(t *testing.T) {
		var q targetQueue
		tgt := Target{ID: "exp_1", Endpoint: "https://a.example", ExportTraces: true}
		require.Equal(t, 0, q.enqueue(tgt, makeTestEvents("t1", 0, 10), 2, 100))
		require.Equal(t, 0, q.enqueue(tgt, makeTestEvents("t1", 10, 5), 2, 100))
		require.Equal(t, 0, q.enqueue(tgt, makeTestEvents("t1", 15, 4), 2, 100))

		var gotIDs []string
		var batchLens []int
		for {
			_, evs, ep, ok := q.popBatch(4)
			if !ok {
				break
			}
			require.Equal(t, uint64(2), ep)
			require.LessOrEqual(t, len(evs), 4)
			batchLens = append(batchLens, len(evs))
			for _, ev := range evs {
				gotIDs = append(gotIDs, ev.RequestID)
			}
		}
		require.Equal(t, []int{4, 4, 4, 4, 3}, batchLens)
		require.Len(t, gotIDs, 19)
		for i := range 19 {
			require.Equal(t, fmt.Sprintf("lrq_t1_%d", i), gotIDs[i])
		}
		require.Equal(t, 0, q.queuedEvents)
	})

	t.Run("does_not_coalesce_across_any_target_config_or_epoch_change", func(t *testing.T) {
		base := Target{
			ID:            "exp_1",
			Endpoint:      "https://v1.example",
			ServiceName:   "svc-a",
			Headers:       map[string]string{"Authorization": "Bearer old"},
			ExportTraces:  true,
			ExportMetrics: false,
			IncludeBodies: false,
		}
		variants := []struct {
			name string
			mod  func(Target) Target
		}{
			{"id_changed", func(x Target) Target { x.ID = "exp_2"; return x }},
			{"endpoint_changed", func(x Target) Target { x.Endpoint = "https://v2.example"; return x }},
			{"service_changed", func(x Target) Target { x.ServiceName = "svc-b"; return x }},
			{"traces_changed", func(x Target) Target { x.ExportTraces = false; return x }},
			{"metrics_changed", func(x Target) Target { x.ExportMetrics = true; return x }},
			{"include_bodies_changed", func(x Target) Target { x.IncludeBodies = true; return x }},
			{"header_value_changed", func(x Target) Target { x.Headers = map[string]string{"Authorization": "Bearer new"}; return x }},
			{"header_key_added", func(x Target) Target {
				x.Headers = map[string]string{"Authorization": "Bearer old", "X-Env": "prod"}
				return x
			}},
		}
		for _, tc := range variants {
			t.Run(tc.name, func(t *testing.T) {
				var q targetQueue
				other := tc.mod(base)
				require.Equal(t, 0, q.enqueue(base, makeTestEvents("t1", 0, 2), 0, 64))
				require.Equal(t, 0, q.enqueue(other, makeTestEvents("t1", 2, 2), 0, 64))

				tgt1, ev1, _, ok := q.popBatch(64)
				require.True(t, ok)
				require.Equal(t, base, tgt1)
				require.Len(t, ev1, 2)

				tgt2, ev2, _, ok := q.popBatch(64)
				require.True(t, ok)
				require.Equal(t, other, tgt2)
				require.Len(t, ev2, 2)

				_, _, _, ok = q.popBatch(64)
				require.False(t, ok)
			})
		}

		var qEpoch targetQueue
		require.Equal(t, 0, qEpoch.enqueue(base, makeTestEvents("t1", 0, 2), 1, 64))
		require.Equal(t, 0, qEpoch.enqueue(base, makeTestEvents("t1", 2, 2), 2, 64))
		_, ev1, ep1, ok := qEpoch.popBatch(64)
		require.True(t, ok)
		require.Equal(t, uint64(1), ep1)
		require.Len(t, ev1, 2)
		_, ev2, ep2, ok := qEpoch.popBatch(64)
		require.True(t, ok)
		require.Equal(t, uint64(2), ep2)
		require.Len(t, ev2, 2)

		var q targetQueue
		tNil := Target{ID: "exp_1", Endpoint: "https://v1.example", Headers: nil, ExportTraces: true}
		tEmpty := Target{ID: "exp_1", Endpoint: "https://v1.example", Headers: map[string]string{}, ExportTraces: true}
		require.Equal(t, 0, q.enqueue(tNil, makeTestEvents("t1", 0, 2), 3, 64))
		require.Equal(t, 0, q.enqueue(tEmpty, makeTestEvents("t1", 2, 2), 3, 64))
		_, evs, ep, ok := q.popBatch(64)
		require.True(t, ok)
		require.Equal(t, uint64(3), ep)
		require.Len(t, evs, 4)
	})

	t.Run("compaction_clear_and_drop_older_epoch", func(t *testing.T) {
		var q targetQueue
		tgt := Target{ID: "exp_1", Endpoint: "https://a.example", ExportTraces: true}
		for i := range 80 {
			require.Equal(t, 0, q.enqueue(tgt, makeTestEvents("t1", i, 1), 0, 100))
		}
		for range 45 {
			_, evs, _, ok := q.popBatch(1)
			require.True(t, ok)
			require.Len(t, evs, 1)
		}
		require.Equal(t, 35, q.queuedEvents)
		require.Equal(t, 35, q.clear())
		require.Equal(t, 0, q.queuedEvents)
		require.Empty(t, q.batches)
		require.Equal(t, 0, q.head)

		require.Equal(t, 0, q.enqueue(tgt, makeTestEvents("t1", 0, 3), 1, 64))
		require.Equal(t, 0, q.enqueue(tgt, makeTestEvents("t1", 3, 4), 2, 64))
		require.Equal(t, 0, q.enqueue(tgt, makeTestEvents("t1", 7, 5), 3, 64))
		require.Equal(t, 7, q.dropOlderThanEpoch(3))
		require.Equal(t, 5, q.queuedEvents)
		_, evs, ep, ok := q.popBatch(64)
		require.True(t, ok)
		require.Equal(t, uint64(3), ep)
		require.Len(t, evs, 5)
		require.Equal(t, "lrq_t1_7", evs[0].RequestID)
	})
}

func TestExporterSlow200TenantIsolationAndPerTargetDrop(t *testing.T) {
	t.Parallel()

	const (
		healthyTenants  = 20
		eventsPerTenant = 30
		slowEvents      = 600
		healthyTotal    = healthyTenants * eventsPerTenant
		platformTotal   = healthyTotal + slowEvents
	)

	var (
		logMu  sync.Mutex
		logBuf bytes.Buffer
	)
	logger := slog.New(slog.NewTextHandler(&syncWriter{mu: &logMu, w: &logBuf}, &slog.HandlerOptions{Level: slog.LevelDebug}))

	targets := make(map[string][]Target, healthyTenants+1)
	targets["tnt_slow"] = []Target{{
		ID:           "exp_slow",
		Endpoint:     "https://slow-secret-collector.example.com/tnt_slow",
		Headers:      map[string]string{"Authorization": "Bearer super-secret-slow-token"},
		ExportTraces: true,
	}}
	for i := range healthyTenants {
		tid := fmt.Sprintf("tnt_ok_%02d", i)
		targets[tid] = []Target{{
			ID:           "exp_" + tid,
			Endpoint:     "https://ok.example.com/" + tid,
			ExportTraces: true,
		}}
	}

	var (
		platformSpans atomic.Int64
		healthySpans  atomic.Int64
		slowSpans     atomic.Int64
		releaseSlow   = make(chan struct{})
	)
	platformClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			platformSpans.Add(countRequestSpans(r))
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
		}),
	}
	tenantClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			spans := countRequestSpans(r)
			if strings.Contains(r.URL.Path, "/tnt_slow/") {
				timer := time.NewTimer(150 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
				case <-releaseSlow:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				slowSpans.Add(spans)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}
			healthySpans.Add(spans)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
		}),
	}

	exp := NewExporter(ExporterOptions{
		PlatformTarget: &Target{
			Endpoint:     "https://platform.example.com",
			Headers:      map[string]string{"Authorization": "Bearer super-secret-platform-token"},
			ExportTraces: true,
		},
		TenantLoader:   &staticBatchLoader{targets: targets},
		BatchSize:      32,
		FlushInterval:  10 * time.Millisecond,
		PlatformClient: platformClient,
		TenantClient:   tenantClient,
		Logger:         logger,
	})

	start := time.Now()
	for i := range slowEvents {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:          fmt.Sprintf("lrq_slow_%d", i),
			TenantID:           "tnt_slow",
			Status:             "ok",
			StatusCode:         200,
			RequestBodyPreview: "top-secret-prompt-preview",
			OccurredAt:         start,
		}))
		if i < healthyTotal {
			tid := fmt.Sprintf("tnt_ok_%02d", i%healthyTenants)
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_ok_%d", i),
				TenantID:   tid,
				Status:     "ok",
				StatusCode: 200,
				OccurredAt: start,
			}))
		}
		if (i+1)%32 == 0 {
			time.Sleep(200 * time.Microsecond)
		}
	}

	require.Eventually(t, func() bool {
		return platformSpans.Load() == platformTotal && healthySpans.Load() == healthyTotal
	}, 2*time.Second, 2*time.Millisecond, "platform and healthy tenants must not stall or drop behind slow-200 tenant")

	require.Equal(t, int64(0), exp.dropped.Load(), "ingress queue must not drop")
	require.Equal(t, int64(0), exp.platformDropped.Load(), "platform queue must not drop")
	require.Equal(t, int64(0), exp.tenantRouterDropped.Load(), "tenant router queue must not drop")
	require.Greater(t, exp.tenantTargetDropped.Load(), int64(0), "slow tenant queue must drop its own excess events")

	close(releaseSlow)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))
	require.Equal(t, int64(slowEvents), slowSpans.Load()+exp.tenantTargetDropped.Load(),
		"slow tenant delivered + dropped must account for all slow events")

	logMu.Lock()
	logs := logBuf.String()
	logMu.Unlock()
	require.NotContains(t, logs, "super-secret-slow-token")
	require.NotContains(t, logs, "super-secret-platform-token")
	require.NotContains(t, logs, "slow-secret-collector.example.com")
	require.NotContains(t, logs, "top-secret-prompt-preview")
}

func TestExporterTimeoutStormIsolationAndBackoff(t *testing.T) {
	t.Parallel()

	const (
		numTimeout = 16
		numHealthy = 20
	)
	targets := make(map[string][]Target, numTimeout+numHealthy)
	for i := range numTimeout {
		tid := fmt.Sprintf("tnt_dead_%02d", i)
		targets[tid] = []Target{{ID: "exp_" + tid, Endpoint: "https://dead.example.com/" + tid, ExportTraces: true}}
	}
	for i := range numHealthy {
		tid := fmt.Sprintf("tnt_live_%02d", i)
		targets[tid] = []Target{{ID: "exp_" + tid, Endpoint: "https://live.example.com/" + tid, ExportTraces: true}}
	}

	var (
		platformSpans atomic.Int64
		healthySpans  atomic.Int64
		deadAttempts  sync.Map
	)
	platformClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			platformSpans.Add(countRequestSpans(r))
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
		}),
	}
	tenantClient := &http.Client{
		Timeout: 40 * time.Millisecond,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			spans := countRequestSpans(r)
			if strings.Contains(r.URL.Path, "/tnt_dead_") {
				cntAny, _ := deadAttempts.LoadOrStore(r.URL.Path, &atomic.Int64{})
				cntAny.(*atomic.Int64).Add(1)
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			healthySpans.Add(spans)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
		}),
	}

	exp := NewExporter(ExporterOptions{
		PlatformTarget: &Target{Endpoint: "https://platform.example.com", ExportTraces: true},
		TenantLoader:   &staticBatchLoader{targets: targets},
		BatchSize:      36,
		FlushInterval:  10 * time.Millisecond,
		PlatformClient: platformClient,
		TenantClient:   tenantClient,
		Logger:         slog.New(slog.DiscardHandler),
	})

	now := time.Now().UTC()
	for i := range numTimeout {
		require.True(t, exp.Emit(LLMSpanEvent{RequestID: fmt.Sprintf("b0_d_%d", i), TenantID: fmt.Sprintf("tnt_dead_%02d", i), Status: "ok", StatusCode: 200, OccurredAt: now}))
	}
	for i := range numHealthy {
		require.True(t, exp.Emit(LLMSpanEvent{RequestID: fmt.Sprintf("b0_h_%d", i), TenantID: fmt.Sprintf("tnt_live_%02d", i), Status: "ok", StatusCode: 200, OccurredAt: now}))
	}

	require.Eventually(t, func() bool {
		return platformSpans.Load() == numTimeout+numHealthy && healthySpans.Load() == numHealthy
	}, 2*time.Second, 2*time.Millisecond, "healthy tenants and platform must complete despite 16 hanging tenants")

	for round := 1; round <= 2; round++ {
		require.Eventually(t, func() bool {
			for i := range numTimeout {
				v, ok := deadAttempts.Load(fmt.Sprintf("/tnt_dead_%02d/v1/traces", i))
				if !ok || v.(*atomic.Int64).Load() < int64(round) {
					return false
				}
			}
			return true
		}, 3*time.Second, 5*time.Millisecond)
		for i := range numTimeout {
			require.True(t, exp.Emit(LLMSpanEvent{RequestID: fmt.Sprintf("b%d_d_%d", round, i), TenantID: fmt.Sprintf("tnt_dead_%02d", i), Status: "ok", StatusCode: 200, OccurredAt: now}))
		}
		for i := range numHealthy {
			require.True(t, exp.Emit(LLMSpanEvent{RequestID: fmt.Sprintf("b%d_h_%d", round, i), TenantID: fmt.Sprintf("tnt_live_%02d", i), Status: "ok", StatusCode: 200, OccurredAt: now}))
		}
	}

	require.Eventually(t, func() bool {
		nowCheck := time.Now()
		for i := range numTimeout {
			tid := fmt.Sprintf("tnt_dead_%02d", i)
			if !exp.shouldSkipTarget("tenant:"+tid+":exp_"+tid, nowCheck) {
				return false
			}
		}
		return true
	}, 3*time.Second, 5*time.Millisecond)

	for i := range numTimeout {
		require.True(t, exp.Emit(LLMSpanEvent{RequestID: fmt.Sprintf("b3_d_%d", i), TenantID: fmt.Sprintf("tnt_dead_%02d", i), Status: "ok", StatusCode: 200, OccurredAt: now}))
	}
	for i := range numHealthy {
		require.True(t, exp.Emit(LLMSpanEvent{RequestID: fmt.Sprintf("b3_h_%d", i), TenantID: fmt.Sprintf("tnt_live_%02d", i), Status: "ok", StatusCode: 200, OccurredAt: now}))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))

	require.Equal(t, int64(4*(numTimeout+numHealthy)), platformSpans.Load())
	require.Equal(t, int64(4*numHealthy), healthySpans.Load())
	for i := range numTimeout {
		v, ok := deadAttempts.Load(fmt.Sprintf("/tnt_dead_%02d/v1/traces", i))
		require.True(t, ok)
		require.Equal(t, int64(otlpBackoffThreshold), v.(*atomic.Int64).Load(), "backed-off target must not receive 4th attempt")
	}
}

func TestExporterCanceledCloseAbortsInFlightHTTPAndDBWithZeroLeak(t *testing.T) {
	t.Parallel()

	t.Run("stalled_platform_and_tenant_http", func(t *testing.T) {
		var (
			activeReqs    atomic.Int64
			canceledReqs  atomic.Int64
			bothInFlight  = make(chan struct{})
			startedCount  atomic.Int64
			notifyStarted sync.Once
		)
		makeStalledClient := func() *http.Client {
			return &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					_ = countRequestSpans(r)
					activeReqs.Add(1)
					defer activeReqs.Add(-1)
					if startedCount.Add(1) >= 2 {
						notifyStarted.Do(func() { close(bothInFlight) })
					}
					<-r.Context().Done()
					canceledReqs.Add(1)
					return nil, r.Context().Err()
				}),
			}
		}

		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{Endpoint: "https://platform.example.com", ExportTraces: true},
			TenantLoader: &staticBatchLoader{targets: map[string][]Target{
				"tnt_1": {{ID: "exp_1", Endpoint: "https://tenant.example.com", ExportTraces: true}},
			}},
			BatchSize:      1,
			FlushInterval:  time.Minute,
			PlatformClient: makeStalledClient(),
			TenantClient:   makeStalledClient(),
			Logger:         slog.New(slog.DiscardHandler),
		})

		require.True(t, exp.Emit(LLMSpanEvent{RequestID: "lrq_1", TenantID: "tnt_1", Status: "ok", StatusCode: 200, OccurredAt: time.Now().UTC()}))
		select {
		case <-bothInFlight:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for platform and tenant requests to start")
		}

		closeCtx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
		defer cancel()
		err := exp.Close(closeCtx)
		require.ErrorIs(t, err, context.DeadlineExceeded)

		select {
		case <-exp.done:
		case <-time.After(2 * time.Second):
			t.Fatal("exporter goroutines did not exit promptly after canceled Close")
		}
		require.Equal(t, int64(0), activeReqs.Load())
		require.Equal(t, int64(2), canceledReqs.Load())

		exp.targetsMu.Lock()
		require.Empty(t, exp.targets)
		require.Equal(t, 0, exp.activeTenantWorkers)
		require.Empty(t, exp.pendingTargets)
		exp.targetsMu.Unlock()
	})

	t.Run("stalled_db_loader", func(t *testing.T) {
		dbStarted := make(chan struct{})
		dbCanceled := make(chan struct{})
		loader := &fakeBatchLoader{
			batchFn: func(ctx context.Context, _ []string) (map[string][]Target, error) {
				close(dbStarted)
				<-ctx.Done()
				close(dbCanceled)
				return nil, ctx.Err()
			},
		}
		exp := NewExporter(ExporterOptions{
			TenantLoader:  loader,
			BatchSize:     1,
			FlushInterval: time.Minute,
			TenantClient:  newInMemoryOTLPClient(nil),
			Logger:        slog.New(slog.DiscardHandler),
		})
		require.True(t, exp.Emit(LLMSpanEvent{RequestID: "lrq_db", TenantID: "tnt_db", Status: "ok", StatusCode: 200, OccurredAt: time.Now().UTC()}))
		<-dbStarted

		closeCtx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
		defer cancel()
		err := exp.Close(closeCtx)
		require.ErrorIs(t, err, context.DeadlineExceeded)

		select {
		case <-dbCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("DB target lookup context was not canceled on Close timeout")
		}
		select {
		case <-exp.done:
		case <-time.After(2 * time.Second):
			t.Fatal("exporter did not terminate after DB lookup cancel")
		}
	})

	t.Run("already_canceled_close_with_buffered_events", func(t *testing.T) {
		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{Endpoint: "https://platform.example.com", ExportTraces: true},
			BatchSize:      64,
			FlushInterval:  time.Minute,
			PlatformClient: newInMemoryOTLPClient(nil),
			Logger:         slog.New(slog.DiscardHandler),
		})
		for i := range 200 {
			exp.Emit(LLMSpanEvent{RequestID: fmt.Sprintf("lrq_%d", i), TenantID: "tnt_1", OccurredAt: time.Now().UTC()})
		}
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		err := exp.Close(canceledCtx)
		require.ErrorIs(t, err, context.Canceled)
		select {
		case <-exp.done:
		case <-time.After(2 * time.Second):
			t.Fatal("exporter did not terminate after already-canceled Close")
		}
	})
}

func TestExporterTenantChurnNoGoroutineOrMemoryLeak(t *testing.T) {
	const (
		waves        = 6
		waveTenants  = 256
		totalTenants = waves * waveTenants
	)
	loader := &fakeBatchLoader{
		batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
			out := make(map[string][]Target, len(ids))
			for _, tid := range ids {
				out[tid] = []Target{{
					ID:           "exp_" + tid,
					Endpoint:     "https://churn.example.com/" + tid,
					ExportTraces: true,
				}}
			}
			return out, nil
		},
	}

	var delivered atomic.Int64
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			delivered.Add(countRequestSpans(r))
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
		}),
	}

	runtime.GC()
	baselineGoroutines := runtime.NumGoroutine()

	exp := NewExporter(ExporterOptions{
		TenantLoader:  loader,
		BatchSize:     64,
		FlushInterval: 10 * time.Millisecond,
		TenantClient:  client,
		Logger:        slog.New(slog.DiscardHandler),
	})

	now := time.Now().UTC()
	for w := range waves {
		for i := range waveTenants {
			idx := w*waveTenants + i
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_churn_%d", idx),
				TenantID:   fmt.Sprintf("tnt_churn_%04d", idx),
				Status:     "ok",
				StatusCode: 200,
				OccurredAt: now,
			}))
		}
		want := int64((w + 1) * waveTenants)
		require.Eventually(t, func() bool {
			return delivered.Load() == want
		}, 10*time.Second, 2*time.Millisecond)
	}

	require.Equal(t, int64(totalTenants), delivered.Load())
	require.Equal(t, int64(0), exp.dropped.Load())
	require.Equal(t, int64(0), exp.tenantTargetDropped.Load())

	require.Eventually(t, func() bool {
		exp.targetsMu.Lock()
		defer exp.targetsMu.Unlock()
		return len(exp.targets) == 0 && exp.activeTenantWorkers == 0 && len(exp.pendingTargets) == 0
	}, 3*time.Second, 5*time.Millisecond)

	exp.cacheMu.RLock()
	require.LessOrEqual(t, len(exp.cache), otlpCacheMaxEntries)
	exp.cacheMu.RUnlock()

	idleGoroutines := runtime.NumGoroutine()
	require.LessOrEqual(t, idleGoroutines-baselineGoroutines, 16,
		"1,500 transient tenants must not leak idle worker goroutines (baseline=%d idle=%d)",
		baselineGoroutines, idleGoroutines)

	extraTenants := make([]string, otlpCacheMaxEntries+200)
	for i := range extraTenants {
		extraTenants[i] = fmt.Sprintf("tnt_cap_%05d", i)
	}
	_ = exp.resolveTenantTargets(t.Context(), extraTenants)
	exp.cacheMu.RLock()
	require.LessOrEqual(t, len(exp.cache), otlpCacheMaxEntries, "tenant cache size must remain bounded")
	exp.cacheMu.RUnlock()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))
}

func TestExporterPendingTargetsHandoffAndHardCap(t *testing.T) {
	t.Parallel()

	t.Run("handoff_above_max_workers", func(t *testing.T) {
		const numTenants = otlpMaxTargetWorkers + 40
		targets := make(map[string][]Target, numTenants)
		for i := range numTenants {
			tid := fmt.Sprintf("tnt_ho_%03d", i)
			targets[tid] = []Target{{ID: "exp_" + tid, Endpoint: "https://ho.example.com/" + tid, ExportTraces: true}}
		}
		var (
			inFlight    atomic.Int64
			peakWorkers atomic.Int64
			delivered   atomic.Int64
		)
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				cur := inFlight.Add(1)
				for {
					prev := peakWorkers.Load()
					if cur <= prev || peakWorkers.CompareAndSwap(prev, cur) {
						break
					}
				}
				_ = sleepCtx(r.Context(), 3*time.Millisecond)
				inFlight.Add(-1)
				delivered.Add(spans)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		exp := NewExporter(ExporterOptions{
			TenantLoader:  &staticBatchLoader{targets: targets},
			BatchSize:     numTenants,
			FlushInterval: 10 * time.Millisecond,
			TenantClient:  client,
			Logger:        slog.New(slog.DiscardHandler),
		})
		now := time.Now().UTC()
		for i := range numTenants {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_ho_%d", i),
				TenantID:   fmt.Sprintf("tnt_ho_%03d", i),
				OccurredAt: now,
			}))
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(ctx))
		require.Equal(t, int64(numTenants), delivered.Load())
		require.LessOrEqual(t, peakWorkers.Load(), int64(otlpMaxTargetWorkers), "concurrent workers must stay <= otlpMaxTargetWorkers")
		require.Equal(t, int64(0), exp.tenantTargetDropped.Load())
	})

	t.Run("hard_cap_tracked_targets_prevents_unbounded_memory", func(t *testing.T) {
		const totalTargets = otlpMaxTrackedTargets + 25
		release := make(chan struct{})
		targets := make(map[string][]Target, totalTargets)
		for i := range totalTargets {
			tid := fmt.Sprintf("tnt_cap_%04d", i)
			targets[tid] = []Target{{ID: "exp_" + tid, Endpoint: "https://cap.example.com/" + tid, ExportTraces: true}}
		}
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = countRequestSpans(r)
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		exp := NewExporter(ExporterOptions{
			TenantLoader:  &staticBatchLoader{targets: targets},
			BatchSize:     totalTargets,
			FlushInterval: 10 * time.Millisecond,
			TenantClient:  client,
			Logger:        slog.New(slog.DiscardHandler),
		})
		now := time.Now().UTC()
		for i := range totalTargets {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_cap_%d", i),
				TenantID:   fmt.Sprintf("tnt_cap_%04d", i),
				OccurredAt: now,
			}))
		}

		require.Eventually(t, func() bool {
			return exp.tenantTargetDropped.Load() == 25
		}, 5*time.Second, 5*time.Millisecond)

		exp.targetsMu.Lock()
		require.LessOrEqual(t, len(exp.targets), otlpMaxTrackedTargets)
		require.LessOrEqual(t, exp.activeTenantWorkers, otlpMaxTargetWorkers)
		exp.targetsMu.Unlock()

		close(release)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(ctx))
	})
}

func TestExporterSSRFClientSeparationAndPlatformTenantIndependence(t *testing.T) {
	t.Parallel()

	t.Run("distinct_clients_and_default_ssrf_guard", func(t *testing.T) {
		var platformClientHits, tenantClientHits atomic.Int64
		platformClient := newInMemoryOTLPClient(func(url string, _ *http.Request) {
			require.True(t, strings.HasPrefix(url, "https://platform.internal/"), "platform client got non-platform URL: %s", url)
			platformClientHits.Add(1)
		})
		tenantClient := newInMemoryOTLPClient(func(url string, _ *http.Request) {
			require.True(t, strings.HasPrefix(url, "https://tenant.public/"), "tenant client got non-tenant URL: %s", url)
			tenantClientHits.Add(1)
		})
		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{Endpoint: "https://platform.internal", ExportTraces: true},
			TenantLoader: &staticBatchLoader{targets: map[string][]Target{
				"tnt_1": {{ID: "exp_1", Endpoint: "https://tenant.public", ExportTraces: true}},
			}},
			BatchSize:      1,
			FlushInterval:  time.Minute,
			PlatformClient: platformClient,
			TenantClient:   tenantClient,
			Logger:         slog.New(slog.DiscardHandler),
		})
		require.True(t, exp.Emit(LLMSpanEvent{RequestID: "lrq_1", TenantID: "tnt_1", OccurredAt: time.Now().UTC()}))
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(ctx))
		require.Equal(t, int64(1), platformClientHits.Load())
		require.Equal(t, int64(1), tenantClientHits.Load())

		require.NotSame(t, sharedPlatformHTTPClient(), sharedTenantHTTPClient())
		loopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer loopSrv.Close()
		_, errClass, err := ProbeOTLP(t.Context(), nil, loopSrv.URL, nil)
		require.Error(t, err)
		require.Equal(t, "network_error", errClass)
	})

	t.Run("platform_not_stalled_by_hanging_tenant_db", func(t *testing.T) {
		releaseDB := make(chan struct{})
		loader := &fakeBatchLoader{
			batchFn: func(ctx context.Context, _ []string) (map[string][]Target, error) {
				select {
				case <-releaseDB:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return map[string][]Target{}, nil
			},
		}
		var platformSpans atomic.Int64
		platformClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				platformSpans.Add(countRequestSpans(r))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{Endpoint: "https://platform.example.com", ExportTraces: true},
			TenantLoader:   loader,
			BatchSize:      4,
			FlushInterval:  10 * time.Millisecond,
			PlatformClient: platformClient,
			TenantClient:   newInMemoryOTLPClient(nil),
			Logger:         slog.New(slog.DiscardHandler),
		})
		for i := range 8 {
			require.True(t, exp.Emit(LLMSpanEvent{RequestID: fmt.Sprintf("lrq_p_%d", i), TenantID: "tnt_1", OccurredAt: time.Now().UTC()}))
		}
		require.Eventually(t, func() bool { return platformSpans.Load() == 8 }, 2*time.Second, 2*time.Millisecond,
			"platform export must complete even when tenant DB loader is blocked")
		close(releaseDB)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(ctx))
	})

	t.Run("healthy_tenants_not_stalled_by_slow_platform", func(t *testing.T) {
		releasePlatform := make(chan struct{})
		platformClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = countRequestSpans(r)
				select {
				case <-releasePlatform:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		var tenantSpans atomic.Int64
		tenantClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				tenantSpans.Add(countRequestSpans(r))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{Endpoint: "https://platform.example.com", ExportTraces: true},
			TenantLoader: &staticBatchLoader{targets: map[string][]Target{
				"tnt_1": {{ID: "exp_1", Endpoint: "https://t1.example.com", ExportTraces: true}},
			}},
			BatchSize:      2,
			FlushInterval:  10 * time.Millisecond,
			PlatformClient: platformClient,
			TenantClient:   tenantClient,
			Logger:         slog.New(slog.DiscardHandler),
		})
		for i := range 6 {
			require.True(t, exp.Emit(LLMSpanEvent{RequestID: fmt.Sprintf("lrq_t_%d", i), TenantID: "tnt_1", OccurredAt: time.Now().UTC()}))
		}
		require.Eventually(t, func() bool { return tenantSpans.Load() == 6 }, 2*time.Second, 2*time.Millisecond,
			"healthy tenant export must complete even when platform collector is blocked")
		close(releasePlatform)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(ctx))
	})
}

func TestExporterParallelTracesAndMetricsDelivery(t *testing.T) {
	t.Parallel()

	tracesArrived := make(chan struct{})
	metricsArrived := make(chan struct{})
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			_ = countRequestSpans(r)
			switch r.URL.Path {
			case "/v1/traces":
				close(tracesArrived)
				select {
				case <-metricsArrived:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			case "/v1/metrics":
				close(metricsArrived)
				select {
				case <-tracesArrived:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
		}),
	}

	exp := NewExporter(ExporterOptions{
		PlatformTarget: &Target{
			Endpoint:      "https://parallel.example.com",
			ExportTraces:  true,
			ExportMetrics: true,
		},
		BatchSize:      1,
		FlushInterval:  time.Minute,
		PlatformClient: client,
		Logger:         slog.New(slog.DiscardHandler),
	})
	require.True(t, exp.Emit(LLMSpanEvent{RequestID: "lrq_par", TenantID: "tnt_1", OccurredAt: time.Now().UTC()}))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))
}

func TestExporterFallbackParallelismBoundedAndRespectsCancel(t *testing.T) {
	t.Parallel()

	const numTenants = 32
	var (
		inFlight    atomic.Int64
		peakInFly   atomic.Int64
		singleCalls atomic.Int64
	)
	loader := &fakeBatchLoader{
		batchFn: func(_ context.Context, _ []string) (map[string][]Target, error) {
			return nil, errors.New("batch unavailable")
		},
		singleFn: func(ctx context.Context, tid string) ([]Target, error) {
			singleCalls.Add(1)
			cur := inFlight.Add(1)
			for {
				prev := peakInFly.Load()
				if cur <= prev || peakInFly.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			if err := sleepCtx(ctx, 2*time.Millisecond); err != nil {
				return nil, err
			}
			return []Target{{ID: "exp_" + tid, Endpoint: "https://fb.example.com/" + tid, ExportTraces: true}}, nil
		},
	}

	exp := newDirectTestExporter(ExporterOptions{
		TenantLoader: loader,
		TenantClient: newInMemoryOTLPClient(nil),
	})
	ids := make([]string, numTenants)
	for i := range numTenants {
		ids[i] = fmt.Sprintf("tnt_fb_%02d", i)
	}
	res := exp.resolveTenantTargets(t.Context(), ids)
	require.Len(t, res, numTenants)
	require.Equal(t, int64(numTenants), singleCalls.Load())
	require.Greater(t, peakInFly.Load(), int64(1), "fallback should run concurrently")
	require.LessOrEqual(t, peakInFly.Load(), int64(otlpFallbackLoadWorkers), "fallback concurrency must be bounded")

	var cancelCalls atomic.Int64
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancelLoader := &fakeBatchLoader{
		batchFn: func(_ context.Context, _ []string) (map[string][]Target, error) {
			return nil, errors.New("batch unavailable")
		},
		singleFn: func(ctx context.Context, _ string) ([]Target, error) {
			if cancelCalls.Add(1) == 1 {
				cancel()
			}
			if err := sleepCtx(ctx, 50*time.Millisecond); err != nil {
				return nil, err
			}
			return nil, nil
		},
	}
	exp2 := newDirectTestExporter(ExporterOptions{
		TenantLoader: cancelLoader,
		TenantClient: newInMemoryOTLPClient(nil),
	})
	_ = exp2.resolveTenantTargets(cancelCtx, ids)
	require.Less(t, cancelCalls.Load(), int64(numTenants), "canceled fallback must stop scheduling remaining tenants")
}

type syncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func TestExporterRoundRobinFairnessAndAdmissionPastTrackedCap(t *testing.T) {
	t.Parallel()

	t.Run("128_continuously_fed_http200_targets_do_not_starve_target_129", func(t *testing.T) {
		const busyCount = otlpMaxTargetWorkers
		targets := make(map[string][]Target, busyCount+1)
		for i := range busyCount {
			tid := fmt.Sprintf("tnt_busy_%03d", i)
			targets[tid] = []Target{{ID: "exp_" + tid, Endpoint: "https://busy.example.com/" + tid, ExportTraces: true}}
		}
		targets["tnt_fresh_129"] = []Target{{ID: "exp_fresh_129", Endpoint: "https://fresh.example.com/tnt_fresh_129", ExportTraces: true}}

		var (
			busyInFlight atomic.Int64
			freshSpans   atomic.Int64
			stopFeed     = make(chan struct{})
			feedDone     = make(chan struct{})
		)
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				if strings.Contains(r.URL.Path, "/tnt_fresh_129/") {
					freshSpans.Add(spans)
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
				}
				busyInFlight.Add(1)
				defer busyInFlight.Add(-1)
				if err := sleepCtx(r.Context(), 12*time.Millisecond); err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}

		exp := NewExporter(ExporterOptions{
			TenantLoader:  &staticBatchLoader{targets: targets},
			BatchSize:     16,
			FlushInterval: 2 * time.Millisecond,
			TenantClient:  client,
			Logger:        slog.New(slog.DiscardHandler),
		})

		go func() {
			defer close(feedDone)
			seq := 0
			for {
				select {
				case <-stopFeed:
					return
				default:
				}
				now := time.Now().UTC()
				for i := range busyCount {
					exp.Emit(LLMSpanEvent{
						RequestID:  fmt.Sprintf("lrq_busy_%d_%d", seq, i),
						TenantID:   fmt.Sprintf("tnt_busy_%03d", i),
						OccurredAt: now,
					})
				}
				seq++
				time.Sleep(4 * time.Millisecond)
			}
		}()

		require.Eventually(t, func() bool {
			return busyInFlight.Load() >= busyCount
		}, 3*time.Second, 2*time.Millisecond, "all 128 tenant workers must be saturated by busy HTTP-200 targets")

		now := time.Now().UTC()
		for i := range 4 {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_fresh_%d", i),
				TenantID:   "tnt_fresh_129",
				OccurredAt: now,
			}))
		}

		require.Eventually(t, func() bool {
			return freshSpans.Load() == 4
		}, 2*time.Second, 2*time.Millisecond, "target #129 must be served promptly via round-robin while 128 HTTP-200 targets remain continuously fed")

		close(stopFeed)
		<-feedDone
		closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(closeCtx))
	})

	t.Run("512_continuously_fed_targets_admit_healthy_target_513_via_fair_eviction", func(t *testing.T) {
		const pinnedCount = otlpMaxTrackedTargets
		targets := make(map[string][]Target, pinnedCount+1)
		for i := range pinnedCount {
			tid := fmt.Sprintf("tnt_pin_%04d", i)
			targets[tid] = []Target{{ID: "exp_" + tid, Endpoint: "https://pin.example.com/" + tid, ExportTraces: true}}
		}
		targets["tnt_fresh_513"] = []Target{{ID: "exp_fresh_513", Endpoint: "https://fresh.example.com/tnt_fresh_513", ExportTraces: true}}

		var (
			servedAny  atomic.Int64
			freshSpans atomic.Int64
			stopFeed   = make(chan struct{})
			feedDone   = make(chan struct{})
		)
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				if strings.Contains(r.URL.Path, "/tnt_fresh_513/") {
					freshSpans.Add(spans)
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
				}
				if err := sleepCtx(r.Context(), 8*time.Millisecond); err != nil {
					return nil, err
				}
				servedAny.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}

		exp := NewExporter(ExporterOptions{
			TenantLoader:  &staticBatchLoader{targets: targets},
			BatchSize:     64,
			FlushInterval: 2 * time.Millisecond,
			TenantClient:  client,
			Logger:        slog.New(slog.DiscardHandler),
		})

		go func() {
			defer close(feedDone)
			seq := 0
			for {
				select {
				case <-stopFeed:
					return
				default:
				}
				now := time.Now().UTC()
				for i := range pinnedCount {
					exp.Emit(LLMSpanEvent{
						RequestID:  fmt.Sprintf("lrq_pin_%d_%d", seq, i),
						TenantID:   fmt.Sprintf("tnt_pin_%04d", i),
						OccurredAt: now,
					})
				}
				seq++
				time.Sleep(6 * time.Millisecond)
			}
		}()

		require.Eventually(t, func() bool {
			exp.targetsMu.Lock()
			tracked := len(exp.targets)
			hasServedPending := false
			for _, q := range exp.targets {
				if q.inPending && q.servedBatches > 0 {
					hasServedPending = true
					break
				}
			}
			exp.targetsMu.Unlock()
			return tracked == pinnedCount && hasServedPending && servedAny.Load() >= int64(otlpMaxTargetWorkers)
		}, 5*time.Second, 5*time.Millisecond, "512 targets must pin table and complete at least one round-robin batch")

		now := time.Now().UTC()
		require.Eventually(t, func() bool {
			return exp.Emit(LLMSpanEvent{
				RequestID:  "lrq_fresh_513",
				TenantID:   "tnt_fresh_513",
				OccurredAt: now,
			})
		}, 2*time.Second, 1*time.Millisecond)

		require.Eventually(t, func() bool {
			return freshSpans.Load() == 1
		}, 5*time.Second, 5*time.Millisecond, "healthy target #513 must be admitted and delivered despite 512 continuously-fed targets")

		exp.targetsMu.Lock()
		require.LessOrEqual(t, len(exp.targets), otlpMaxTrackedTargets)
		exp.targetsMu.Unlock()
		require.Greater(t, exp.tenantTargetDropped.Load(), int64(0), "evicted victim events must be honestly accounted in tenantTargetDropped")

		close(stopFeed)
		<-feedDone
		closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_ = exp.Close(closeCtx)
	})
}

func TestExporterRouterDrainCapacityMatrixNoHealthyDrops(t *testing.T) {
	t.Parallel()

	for _, bs := range []int{64, 128, 256, 1024} {
		t.Run(fmt.Sprintf("batch_size_%d", bs), func(t *testing.T) {
			t.Parallel()
			gateHit := make(chan struct{})
			releaseGate := make(chan struct{})
			var gateOnce sync.Once
			loader := &fakeBatchLoader{
				batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
					gateOnce.Do(func() {
						close(gateHit)
						<-releaseGate
					})
					out := make(map[string][]Target, len(ids))
					for _, tid := range ids {
						out[tid] = []Target{{
							ID:           "exp_" + tid,
							Endpoint:     "https://matrix.example.com/" + tid,
							ExportTraces: true,
						}}
					}
					return out, nil
				},
			}

			var delivered atomic.Int64
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					delivered.Add(countRequestSpans(r))
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
				}),
			}

			exp := NewExporter(ExporterOptions{
				TenantLoader:  loader,
				BatchSize:     bs,
				FlushInterval: time.Minute,
				TenantClient:  client,
				Logger:        slog.New(slog.DiscardHandler),
			})

			now := time.Now().UTC()
			const totalBatches = 5
			totalEvents := bs * totalBatches
			for i := range bs {
				require.True(t, exp.Emit(LLMSpanEvent{
					RequestID:  fmt.Sprintf("lrq_m0_%d", i),
					TenantID:   "tnt_probe",
					OccurredAt: now,
				}))
			}
			<-gateHit

			for bIdx := 1; bIdx < totalBatches; bIdx++ {
				for i := range bs {
					require.True(t, exp.Emit(LLMSpanEvent{
						RequestID:  fmt.Sprintf("lrq_m%d_%d", bIdx, i),
						TenantID:   "tnt_single_healthy",
						OccurredAt: now,
					}))
				}
				wantQueued := bs * bIdx
				require.Eventually(t, func() bool {
					exp.routerMu.Lock()
					queued := exp.routerQueuedEvents
					exp.routerMu.Unlock()
					return queued == wantQueued
				}, 3*time.Second, 1*time.Millisecond, "batch %d must reach router queue before next batch", bIdx)
			}

			close(releaseGate)

			closeCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			require.NoError(t, exp.Close(closeCtx))

			require.Equal(t, int64(totalEvents), delivered.Load())
			require.Equal(t, int64(0), exp.dropped.Load())
			require.Equal(t, int64(0), exp.tenantRouterDropped.Load())
			require.Equal(t, int64(0), exp.tenantTargetDropped.Load())
		})
	}
}

func TestExporterLoaderErrorRedaction(t *testing.T) {
	t.Parallel()

	secretBatchMarker := "postgres://admin:super-secret-dsn-pass@db.internal/opengent"
	secretSingleMarker := "Bearer top-secret-loader-header-token-xyz"
	secretDeadlineMarker := "dsn-secret-deadline-credential-123"

	var (
		logMu  sync.Mutex
		logBuf bytes.Buffer
	)
	logger := slog.New(slog.NewTextHandler(&syncWriter{mu: &logMu, w: &logBuf}, &slog.HandlerOptions{Level: slog.LevelDebug}))

	loader := &fakeBatchLoader{
		batchFn: func(_ context.Context, _ []string) (map[string][]Target, error) {
			return nil, fmt.Errorf("db query failed: %s", secretBatchMarker)
		},
		singleFn: func(_ context.Context, tid string) ([]Target, error) {
			if tid == "tnt_deadline" {
				return nil, fmt.Errorf("%w: %s", context.DeadlineExceeded, secretDeadlineMarker)
			}
			return nil, fmt.Errorf("decrypt header failed: %s", secretSingleMarker)
		},
	}

	exp := newDirectTestExporter(ExporterOptions{
		TenantLoader: loader,
		TenantClient: newInMemoryOTLPClient(nil),
		Logger:       logger,
	})
	_ = exp.resolveTenantTargets(t.Context(), []string{"tnt_secret", "tnt_deadline"})

	logMu.Lock()
	logs := logBuf.String()
	logMu.Unlock()

	require.Contains(t, logs, "error_class=loader_error")
	require.Contains(t, logs, "error_class=deadline_exceeded")
	require.NotContains(t, logs, secretBatchMarker)
	require.NotContains(t, logs, secretSingleMarker)
	require.NotContains(t, logs, secretDeadlineMarker)
}

func TestExporterConcurrentAndRepeatedCloseSemantics(t *testing.T) {
	t.Parallel()

	t.Run("two_concurrent_close_callers_both_wait_for_done", func(t *testing.T) {
		inFlight := make(chan struct{})
		release := make(chan struct{})
		var completed atomic.Bool
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = countRequestSpans(r)
				close(inFlight)
				<-release
				completed.Store(true)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}

		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{Endpoint: "https://platform.example.com", ExportTraces: true},
			BatchSize:      1,
			FlushInterval:  time.Minute,
			PlatformClient: client,
			Logger:         slog.New(slog.DiscardHandler),
		})
		require.True(t, exp.Emit(LLMSpanEvent{RequestID: "lrq_c1", TenantID: "tnt_1", OccurredAt: time.Now().UTC()}))
		<-inFlight

		errCh := make(chan error, 2)
		for range 2 {
			go func() {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				errCh <- exp.Close(ctx)
			}()
		}

		select {
		case err := <-errCh:
			t.Fatalf("Close returned prematurely while worker was still draining: %v", err)
		case <-time.After(25 * time.Millisecond):
		}

		close(release)
		for range 2 {
			require.NoError(t, <-errCh)
			require.True(t, completed.Load(), "Close must not return nil before drain finishes")
		}
		select {
		case <-exp.done:
		default:
			t.Fatal("exp.done must be closed before Close returns nil")
		}
	})

	t.Run("retry_close_after_timeout_waits_for_worker_teardown_and_repeated_close_after_done", func(t *testing.T) {
		inFlight := make(chan struct{})
		allowExit := make(chan struct{})
		var workerExited atomic.Bool
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = countRequestSpans(r)
				close(inFlight)
				<-r.Context().Done()
				<-allowExit
				workerExited.Store(true)
				return nil, r.Context().Err()
			}),
		}

		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{Endpoint: "https://platform.example.com", ExportTraces: true},
			BatchSize:      1,
			FlushInterval:  time.Minute,
			PlatformClient: client,
			Logger:         slog.New(slog.DiscardHandler),
		})
		require.True(t, exp.Emit(LLMSpanEvent{RequestID: "lrq_c2", TenantID: "tnt_1", OccurredAt: time.Now().UTC()}))
		<-inFlight

		ctx1, cancel1 := context.WithTimeout(t.Context(), 15*time.Millisecond)
		defer cancel1()
		require.ErrorIs(t, exp.Close(ctx1), context.DeadlineExceeded)

		retryDone := make(chan error, 1)
		go func() {
			ctx2, cancel2 := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel2()
			retryDone <- exp.Close(ctx2)
		}()

		select {
		case err := <-retryDone:
			t.Fatalf("retry Close returned nil before canceled worker exited: %v", err)
		case <-time.After(25 * time.Millisecond):
		}

		close(allowExit)
		require.NoError(t, <-retryDone)
		require.True(t, workerExited.Load())

		alreadyCanceled, cancel3 := context.WithCancel(t.Context())
		cancel3()
		require.NoError(t, exp.Close(alreadyCanceled))
	})
}

func TestExporterInvalidateTenantDropsStaleQueuedBatchesFailClosed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		initial   []Target
		updated   []Target
		checkBody func(t *testing.T, bodiesByURL map[string][]string)
	}{
		{
			name: "disable_include_bodies",
			initial: []Target{{
				ID:            "exp_1",
				Endpoint:      "https://collector.example.com/tnt_inv",
				ExportTraces:  true,
				IncludeBodies: true,
			}},
			updated: []Target{{
				ID:            "exp_1",
				Endpoint:      "https://collector.example.com/tnt_inv",
				ExportTraces:  true,
				IncludeBodies: false,
			}},
			checkBody: func(t *testing.T, bodiesByURL map[string][]string) {
				bodies := bodiesByURL["https://collector.example.com/tnt_inv/v1/traces"]
				require.Len(t, bodies, otlpMaxWorkersPerTarget+1, "only in-flight batches and post-invalidation batch should send; queued stale batch must drop")
				traceIDFor := func(reqID string) string {
					sum := sha256.Sum256([]byte(reqID))
					return hex.EncodeToString(sum[:16])
				}
				staleTraceID := traceIDFor("lrq_b2_stale")
				freshTraceID := traceIDFor("lrq_b3_fresh")
				seenOriginal := make(map[string]bool, otlpMaxWorkersPerTarget)
				freshCount := 0
				for _, body := range bodies {
					require.NotContains(t, body, staleTraceID, "queued stale batch must never be exported")
					require.NotContains(t, body, "batch-2-secret-body")
					if strings.Contains(body, freshTraceID) {
						freshCount++
						require.NotContains(t, body, "batch-3-secret-body")
						require.NotContains(t, body, "gen_ai.prompt.preview")
						require.Contains(t, body, "gpt-5.2")
						continue
					}
					matchedOriginal := false
					for i := range otlpMaxWorkersPerTarget {
						origID := traceIDFor(fmt.Sprintf("lrq_b1_%d", i))
						if strings.Contains(body, origID) {
							require.False(t, seenOriginal[origID], "duplicate original batch %s", origID)
							seenOriginal[origID] = true
							require.Contains(t, body, "batch-1-body")
							require.NotContains(t, body, "batch-3-secret-body")
							matchedOriginal = true
							break
						}
					}
					require.True(t, matchedOriginal, "unexpected trace payload recorded: %s", body)
				}
				require.Len(t, seenOriginal, otlpMaxWorkersPerTarget)
				require.Equal(t, 1, freshCount)
			},
		},
		{
			name: "change_endpoint",
			initial: []Target{{
				ID:           "exp_1",
				Endpoint:     "https://old.example.com/tnt_inv",
				ExportTraces: true,
			}},
			updated: []Target{{
				ID:           "exp_1",
				Endpoint:     "https://new.example.com/tnt_inv",
				ExportTraces: true,
			}},
			checkBody: func(t *testing.T, bodiesByURL map[string][]string) {
				oldBodies := bodiesByURL["https://old.example.com/tnt_inv/v1/traces"]
				newBodies := bodiesByURL["https://new.example.com/tnt_inv/v1/traces"]
				require.Len(t, oldBodies, otlpMaxWorkersPerTarget, "queued stale batch must not hit old endpoint")
				require.Len(t, newBodies, 1, "fresh batch must hit new endpoint")
				staleSum := sha256.Sum256([]byte("lrq_b2_stale"))
				staleTraceID := hex.EncodeToString(staleSum[:16])
				freshSum := sha256.Sum256([]byte("lrq_b3_fresh"))
				freshTraceID := hex.EncodeToString(freshSum[:16])
				for _, b := range oldBodies {
					require.NotContains(t, b, staleTraceID)
					require.NotContains(t, b, freshTraceID)
				}
				require.Contains(t, newBodies[0], freshTraceID)
				require.NotContains(t, newBodies[0], staleTraceID)
			},
		},
		{
			name: "revoke_exporter",
			initial: []Target{{
				ID:           "exp_1",
				Endpoint:     "https://revoked.example.com/tnt_inv",
				ExportTraces: true,
			}},
			updated: nil,
			checkBody: func(t *testing.T, bodiesByURL map[string][]string) {
				revBodies := bodiesByURL["https://revoked.example.com/tnt_inv/v1/traces"]
				require.Len(t, revBodies, otlpMaxWorkersPerTarget, "queued batch must not export after revocation")
				staleSum := sha256.Sum256([]byte("lrq_b2_stale"))
				staleTraceID := hex.EncodeToString(staleSum[:16])
				freshSum := sha256.Sum256([]byte("lrq_b3_fresh"))
				freshTraceID := hex.EncodeToString(freshSum[:16])
				for _, b := range revBodies {
					require.NotContains(t, b, staleTraceID)
					require.NotContains(t, b, freshTraceID)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var (
				cfgMu      sync.RWMutex
				currentCfg = tc.initial
				bodyMu     sync.Mutex
				bodies     = map[string][]string{}
				firstHit   = make(chan struct{})
				release1   = make(chan struct{})
				hitNum     atomic.Int32
			)
			loader := &fakeBatchLoader{
				batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
					cfgMu.RLock()
					cfg := currentCfg
					cfgMu.RUnlock()
					out := make(map[string][]Target, len(ids))
					for _, tid := range ids {
						out[tid] = cfg
					}
					return out, nil
				},
			}
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					raw, _ := io.ReadAll(r.Body)
					_ = r.Body.Close()
					n := hitNum.Add(1)
					if n <= int32(otlpMaxWorkersPerTarget) {
						if n == int32(otlpMaxWorkersPerTarget) {
							close(firstHit)
						}
						<-release1
					}
					bodyMu.Lock()
					bodies[r.URL.String()] = append(bodies[r.URL.String()], string(raw))
					bodyMu.Unlock()
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
				}),
			}

			exp := NewExporter(ExporterOptions{
				TenantLoader:  loader,
				BatchSize:     1,
				FlushInterval: time.Minute,
				TenantClient:  client,
				Logger:        slog.New(slog.DiscardHandler),
			})

			now := time.Now().UTC()
			for i := range otlpMaxWorkersPerTarget {
				require.True(t, exp.Emit(LLMSpanEvent{
					RequestID:          fmt.Sprintf("lrq_b1_%d", i),
					TenantID:           "tnt_inv",
					RequestedModel:     "gpt-5.2",
					RequestBodyPreview: "batch-1-body",
					OccurredAt:         now,
				}))
			}
			<-firstHit

			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:          "lrq_b2_stale",
				TenantID:           "tnt_inv",
				RequestedModel:     "gpt-5.2",
				RequestBodyPreview: "batch-2-secret-body",
				OccurredAt:         now,
			}))
			require.Eventually(t, func() bool {
				exp.targetsMu.Lock()
				defer exp.targetsMu.Unlock()
				q := exp.targets["tenant:tnt_inv:exp_1"]
				return q != nil && q.queuedEvents == 1
			}, 2*time.Second, 1*time.Millisecond, "batch 2 must be queued under old config before InvalidateTenant")

			cfgMu.Lock()
			currentCfg = tc.updated
			cfgMu.Unlock()
			exp.InvalidateTenant("tnt_inv")

			close(release1)

			require.Eventually(t, func() bool {
				return exp.tenantInvalidatedDropped.Load() == 1
			}, 2*time.Second, 1*time.Millisecond, "queued stale batch 2 must be dropped fail-closed after InvalidateTenant")

			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:          "lrq_b3_fresh",
				TenantID:           "tnt_inv",
				RequestedModel:     "gpt-5.2",
				RequestBodyPreview: "batch-3-secret-body",
				OccurredAt:         now,
			}))

			closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			require.NoError(t, exp.Close(closeCtx))

			bodyMu.Lock()
			tc.checkBody(t, bodies)
			bodyMu.Unlock()
		})
	}
}

func TestExporterCanceledCloseAbortsPendingTargetsAndDualTracesMetrics(t *testing.T) {
	t.Parallel()

	const numTenants = otlpMaxTargetWorkers + 32
	targets := make(map[string][]Target, numTenants)
	for i := range numTenants {
		tid := fmt.Sprintf("tnt_pend_%03d", i)
		targets[tid] = []Target{{
			ID:            "exp_" + tid,
			Endpoint:      "https://pend.example.com/" + tid,
			ExportTraces:  true,
			ExportMetrics: true,
		}}
	}

	var (
		activeReqs      atomic.Int64
		platformTraces  atomic.Int64
		platformMetrics atomic.Int64
	)
	makeBlockingClient := func(isPlatform bool) *http.Client {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = countRequestSpans(r)
				activeReqs.Add(1)
				defer activeReqs.Add(-1)
				if isPlatform {
					if strings.HasSuffix(r.URL.Path, "/v1/traces") {
						platformTraces.Add(1)
					} else if strings.HasSuffix(r.URL.Path, "/v1/metrics") {
						platformMetrics.Add(1)
					}
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			}),
		}
	}

	exp := NewExporter(ExporterOptions{
		PlatformTarget: &Target{
			Endpoint:      "https://platform.example.com",
			ExportTraces:  true,
			ExportMetrics: true,
		},
		TenantLoader:   &staticBatchLoader{targets: targets},
		BatchSize:      numTenants,
		FlushInterval:  10 * time.Millisecond,
		PlatformClient: makeBlockingClient(true),
		TenantClient:   makeBlockingClient(false),
		Logger:         slog.New(slog.DiscardHandler),
	})

	now := time.Now().UTC()
	for i := range numTenants {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  fmt.Sprintf("lrq_pend_%d", i),
			TenantID:   fmt.Sprintf("tnt_pend_%03d", i),
			OccurredAt: now,
		}))
	}

	require.Eventually(t, func() bool {
		exp.targetsMu.Lock()
		active := exp.activeTenantWorkers
		pending := len(exp.pendingTargets) - exp.pendingHead
		exp.targetsMu.Unlock()
		return active == otlpMaxTargetWorkers && pending >= 32 && platformTraces.Load() == 1 && platformMetrics.Load() == 1
	}, 5*time.Second, 2*time.Millisecond, "must observe 128 active tenant workers, >=32 pending targets, and parallel platform traces+metrics in flight")

	closeCtx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, exp.Close(closeCtx), context.DeadlineExceeded)

	select {
	case <-exp.done:
	case <-time.After(3 * time.Second):
		t.Fatal("exporter did not exit promptly after Close timeout")
	}

	require.Equal(t, int64(0), activeReqs.Load(), "all in-flight trace+metric HTTP requests must terminate")

	exp.targetsMu.Lock()
	require.Equal(t, 0, exp.activeTenantWorkers)
	require.Empty(t, exp.pendingTargets)
	require.Empty(t, exp.targets)
	exp.targetsMu.Unlock()

	exp.platformMu.Lock()
	require.Equal(t, 0, exp.platformQ.activeWorkers)
	require.Equal(t, 0, exp.platformQ.queuedEvents)
	exp.platformMu.Unlock()

	exp.routerMu.Lock()
	require.Equal(t, 0, exp.routerQueuedEvents)
	require.Empty(t, exp.routerBatches)
	exp.routerMu.Unlock()
}

func TestExporterCacheEpochRolloverForcesReloadAndCancelsActiveSend(t *testing.T) {
	t.Parallel()

	t.Run("rollover_clears_cache_and_forces_reload", func(t *testing.T) {
		var (
			cfgMu   sync.RWMutex
			version = "v1"
			hitMu   sync.Mutex
			hits    = map[string]int{}
		)
		loader := &fakeBatchLoader{
			batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
				cfgMu.RLock()
				v := version
				cfgMu.RUnlock()
				out := make(map[string][]Target, len(ids))
				for _, tid := range ids {
					out[tid] = []Target{{
						ID:           "exp_" + v + "_" + tid,
						Endpoint:     "https://" + v + ".example.com/" + tid,
						ExportTraces: true,
					}}
				}
				return out, nil
			},
		}
		client := newInMemoryOTLPClient(func(url string, _ *http.Request) {
			hitMu.Lock()
			hits[url]++
			hitMu.Unlock()
		})

		exp := newDirectTestExporter(ExporterOptions{
			TenantLoader: loader,
			TenantClient: client,
		})
		ev := []LLMSpanEvent{{RequestID: "lrq_roll_1", TenantID: "tnt_keep", Status: "ok", StatusCode: 200, OccurredAt: time.Now().UTC()}}

		exp.flushBatch(ev)
		exp.flushBatch(ev)
		batchCalls, _ := loader.snapshot()
		require.Len(t, batchCalls, 1)

		for i := range otlpCacheEpochMaxEntries + 1 {
			exp.InvalidateTenant(fmt.Sprintf("tnt_other_%04d", i))
		}

		exp.cacheMu.RLock()
		require.Greater(t, exp.cacheEpochBase, uint64(0))
		require.Empty(t, exp.cache)
		exp.cacheMu.RUnlock()

		cfgMu.Lock()
		version = "v2"
		cfgMu.Unlock()

		exp.flushBatch(ev)
		batchCalls, _ = loader.snapshot()
		require.Len(t, batchCalls, 2)
		require.Equal(t, []string{"tnt_keep"}, batchCalls[1])

		hitMu.Lock()
		require.Equal(t, 2, hits["https://v1.example.com/tnt_keep/v1/traces"])
		require.Equal(t, 1, hits["https://v2.example.com/tnt_keep/v1/traces"])
		hitMu.Unlock()
	})

	t.Run("mismatched_cache_entry_epoch_treated_as_miss", func(t *testing.T) {
		var batchLoads, singleLoads atomic.Int64
		batchLoader := &fakeBatchLoader{
			batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
				batchLoads.Add(1)
				out := make(map[string][]Target, len(ids))
				for _, tid := range ids {
					out[tid] = []Target{{ID: "exp_fresh", Endpoint: "https://fresh.example.com/" + tid, ExportTraces: true}}
				}
				return out, nil
			},
			singleFn: func(_ context.Context, tid string) ([]Target, error) {
				singleLoads.Add(1)
				return []Target{{ID: "exp_single_fresh", Endpoint: "https://single-fresh.example.com/" + tid, ExportTraces: true}}, nil
			},
		}

		exp := newDirectTestExporter(ExporterOptions{
			TenantLoader: batchLoader,
			TenantClient: newInMemoryOTLPClient(nil),
		})
		exp.cacheMu.Lock()
		exp.cacheEpoch["tnt_mm"] = 2
		exp.cache["tnt_mm"] = cachedTenantTargets{
			targets:   []Target{{ID: "exp_stale", Endpoint: "https://stale.example.com/tnt_mm", ExportTraces: true}},
			epoch:     1,
			expiresAt: time.Now().Add(time.Minute),
		}
		exp.cacheMu.Unlock()

		res := exp.resolveTenantTargets(t.Context(), []string{"tnt_mm"})
		require.Equal(t, int64(1), batchLoads.Load())
		require.Equal(t, "exp_fresh", res["tnt_mm"].targets[0].ID)
		require.Equal(t, uint64(2), res["tnt_mm"].epoch)

		exp.cacheMu.Lock()
		exp.cacheEpoch["tnt_mm_single"] = 3
		exp.cache["tnt_mm_single"] = cachedTenantTargets{
			targets:   []Target{{ID: "exp_stale_single", Endpoint: "https://stale.example.com/single", ExportTraces: true}},
			epoch:     1,
			expiresAt: time.Now().Add(time.Minute),
		}
		exp.cacheMu.Unlock()

		gotTargets, gotEpoch := exp.loadTenantTargets(t.Context(), "tnt_mm_single")
		require.Equal(t, int64(1), singleLoads.Load())
		require.Equal(t, "exp_single_fresh", gotTargets[0].ID)
		require.Equal(t, uint64(3), gotEpoch)
	})

	t.Run("rollover_cancels_active_send_without_tripping_backoff", func(t *testing.T) {
		inFlight := make(chan struct{})
		canceled := make(chan struct{})
		var (
			inFlightOnce sync.Once
			cancelOnce   sync.Once
		)
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = countRequestSpans(r)
				inFlightOnce.Do(func() { close(inFlight) })
				<-r.Context().Done()
				cancelOnce.Do(func() { close(canceled) })
				return nil, r.Context().Err()
			}),
		}
		exp := NewExporter(ExporterOptions{
			TenantLoader: &staticBatchLoader{targets: map[string][]Target{
				"tnt_active": {{ID: "exp_active", Endpoint: "https://active.example.com/tnt_active", ExportTraces: true}},
			}},
			BatchSize:     1,
			FlushInterval: time.Minute,
			TenantClient:  client,
			Logger:        slog.New(slog.DiscardHandler),
		})

		require.True(t, exp.Emit(LLMSpanEvent{RequestID: "lrq_roll_active", TenantID: "tnt_active", OccurredAt: time.Now().UTC()}))
		<-inFlight

		for i := range otlpCacheEpochMaxEntries + 1 {
			exp.InvalidateTenant(fmt.Sprintf("tnt_roll_trig_%04d", i))
		}

		select {
		case <-canceled:
		case <-time.After(3 * time.Second):
			t.Fatal("active tenant send was not canceled on cacheEpoch rollover")
		}

		closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(closeCtx))

		require.Equal(t, int64(1), exp.tenantInvalidatedDropped.Load())
		exp.backoffMu.Lock()
		require.Empty(t, exp.backoff)
		exp.backoffMu.Unlock()
		exp.cancelsMu.Lock()
		require.Empty(t, exp.activeTenantCancels)
		exp.cancelsMu.Unlock()
	})
}

func TestExporterInvalidateTenantCancelsCheckToSendGapAndInFlightWithoutBackoff(t *testing.T) {
	t.Parallel()

	t.Run("check_to_send_gap_aborts_before_http_and_no_backoff", func(t *testing.T) {
		const rounds = otlpBackoffThreshold + 2
		var (
			cfgMu      sync.RWMutex
			endpoint   = "https://stale.example.com/tnt_gap"
			staleHits  atomic.Int64
			freshHits  atomic.Int64
			hookMu     sync.Mutex
			hookActive = true
			atGap      = make(chan struct{}, 1)
			releaseGap = make(chan struct{}, 1)
		)
		loader := &fakeBatchLoader{
			batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
				cfgMu.RLock()
				ep := endpoint
				cfgMu.RUnlock()
				out := make(map[string][]Target, len(ids))
				for _, tid := range ids {
					out[tid] = []Target{{ID: "exp_gap", Endpoint: ep, ExportTraces: true}}
				}
				return out, nil
			},
		}
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				if r.URL.Host == "stale.example.com" {
					staleHits.Add(spans)
				} else {
					freshHits.Add(spans)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}

		exp := NewExporter(ExporterOptions{
			TenantLoader:  loader,
			BatchSize:     1,
			FlushInterval: time.Minute,
			TenantClient:  client,
			Logger:        slog.New(slog.DiscardHandler),
		})
		exp.beforeTenantSend = func(tenantID string) {
			hookMu.Lock()
			active := hookActive
			hookMu.Unlock()
			if !active || tenantID != "tnt_gap" {
				return
			}
			atGap <- struct{}{}
			<-releaseGap
		}

		now := time.Now().UTC()
		for r := range rounds {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_gap_%d", r),
				TenantID:   "tnt_gap",
				OccurredAt: now,
			}))
			select {
			case <-atGap:
			case <-time.After(3 * time.Second):
				t.Fatalf("round %d: timed out reaching check-to-send gap", r)
			}
			exp.InvalidateTenant("tnt_gap")
			releaseGap <- struct{}{}
			wantDropped := int64(r + 1)
			require.Eventually(t, func() bool {
				return exp.tenantInvalidatedDropped.Load() == wantDropped
			}, 3*time.Second, 1*time.Millisecond)
		}

		require.Equal(t, int64(0), staleHits.Load(), "stale HTTP request must never be issued when invalidated in check-to-send gap")
		require.False(t, exp.shouldSkipTarget("tenant:tnt_gap:exp_gap", time.Now()))
		exp.backoffMu.Lock()
		require.Empty(t, exp.backoff)
		exp.backoffMu.Unlock()

		hookMu.Lock()
		hookActive = false
		hookMu.Unlock()
		cfgMu.Lock()
		endpoint = "https://fresh.example.com/tnt_gap"
		cfgMu.Unlock()

		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  "lrq_gap_fresh",
			TenantID:   "tnt_gap",
			OccurredAt: now,
		}))

		closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(closeCtx))

		require.Equal(t, int64(0), staleHits.Load())
		require.Equal(t, int64(1), freshHits.Load())
		exp.cancelsMu.Lock()
		require.Empty(t, exp.activeTenantCancels)
		exp.cancelsMu.Unlock()
	})

	t.Run("mid_http_invalidation_aborts_stale_send_and_no_backoff", func(t *testing.T) {
		const rounds = otlpBackoffThreshold + 1
		var (
			cfgMu          sync.RWMutex
			endpoint       = "https://stale.example.com/tnt_mid"
			staleCompleted atomic.Int64
			staleCanceled  atomic.Int64
			freshDelivered atomic.Int64
			inFlight       = make(chan struct{}, 1)
		)
		loader := &fakeBatchLoader{
			batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
				cfgMu.RLock()
				ep := endpoint
				cfgMu.RUnlock()
				out := make(map[string][]Target, len(ids))
				for _, tid := range ids {
					out[tid] = []Target{{ID: "exp_mid", Endpoint: ep, ExportTraces: true}}
				}
				return out, nil
			},
		}
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				if r.URL.Host == "stale.example.com" {
					inFlight <- struct{}{}
					timer := time.NewTimer(5 * time.Second)
					defer timer.Stop()
					select {
					case <-r.Context().Done():
						staleCanceled.Add(1)
						return nil, r.Context().Err()
					case <-timer.C:
						staleCompleted.Add(spans)
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
					}
				}
				freshDelivered.Add(spans)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}

		exp := NewExporter(ExporterOptions{
			TenantLoader:  loader,
			BatchSize:     1,
			FlushInterval: time.Minute,
			TenantClient:  client,
			Logger:        slog.New(slog.DiscardHandler),
		})

		now := time.Now().UTC()
		for r := range rounds {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_mid_%d", r),
				TenantID:   "tnt_mid",
				OccurredAt: now,
			}))
			select {
			case <-inFlight:
			case <-time.After(3 * time.Second):
				t.Fatalf("round %d: timed out waiting for stale HTTP request", r)
			}
			exp.InvalidateTenant("tnt_mid")
			want := int64(r + 1)
			require.Eventually(t, func() bool {
				return staleCanceled.Load() == want && exp.tenantInvalidatedDropped.Load() == want
			}, 3*time.Second, 1*time.Millisecond)
		}

		require.Equal(t, int64(0), staleCompleted.Load())
		require.False(t, exp.shouldSkipTarget("tenant:tnt_mid:exp_mid", time.Now()))
		exp.backoffMu.Lock()
		require.Empty(t, exp.backoff)
		exp.backoffMu.Unlock()

		cfgMu.Lock()
		endpoint = "https://new.example.com/tnt_mid"
		cfgMu.Unlock()

		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  "lrq_mid_fresh",
			TenantID:   "tnt_mid",
			OccurredAt: now,
		}))

		closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(closeCtx))

		require.Equal(t, int64(0), staleCompleted.Load())
		require.Equal(t, int64(rounds), staleCanceled.Load())
		require.Equal(t, int64(1), freshDelivered.Load())
		exp.cancelsMu.Lock()
		require.Empty(t, exp.activeTenantCancels)
		exp.cancelsMu.Unlock()
	})
}
