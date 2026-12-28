package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newInMemoryOTLPClient(onReq func(url string, req *http.Request)) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
			}
			if onReq != nil {
				onReq(r.URL.String(), r)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     make(http.Header),
			}, nil
		}),
	}
}

type fakeBatchLoader struct {
	mu          sync.Mutex
	batchCalls  [][]string
	singleCalls []string
	batchFn     func(ctx context.Context, tenantIDs []string) (map[string][]Target, error)
	singleFn    func(ctx context.Context, tenantID string) ([]Target, error)
}

func (l *fakeBatchLoader) LoadTenantsOTLPTargets(ctx context.Context, tenantIDs []string) (map[string][]Target, error) {
	cp := append([]string(nil), tenantIDs...)
	l.mu.Lock()
	l.batchCalls = append(l.batchCalls, cp)
	l.mu.Unlock()
	return l.batchFn(ctx, cp)
}

func (l *fakeBatchLoader) LoadTenantOTLPTargets(ctx context.Context, tenantID string) ([]Target, error) {
	l.mu.Lock()
	l.singleCalls = append(l.singleCalls, tenantID)
	l.mu.Unlock()
	if l.singleFn == nil {
		return nil, errors.New("unexpected single load")
	}
	return l.singleFn(ctx, tenantID)
}

func (l *fakeBatchLoader) snapshot() (batchCalls [][]string, singleCalls []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, call := range l.batchCalls {
		batchCalls = append(batchCalls, append([]string(nil), call...))
	}
	singleCalls = append([]string(nil), l.singleCalls...)
	return batchCalls, singleCalls
}

type legacyOnlyLoader struct {
	mu          sync.Mutex
	singleCalls []string
	fn          func(ctx context.Context, tenantID string) ([]Target, error)
}

func (l *legacyOnlyLoader) LoadTenantOTLPTargets(ctx context.Context, tenantID string) ([]Target, error) {
	l.mu.Lock()
	l.singleCalls = append(l.singleCalls, tenantID)
	l.mu.Unlock()
	return l.fn(ctx, tenantID)
}

func (l *legacyOnlyLoader) calls() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.singleCalls...)
}

func newDirectTestExporter(opts ExporterOptions) *Exporter {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Exporter{
		platformTarget: opts.PlatformTarget,
		tenantLoader:   opts.TenantLoader,
		batchSize:      defaultBatchSize,
		flushInterval:  defaultFlushInterval,
		platformClient: opts.PlatformClient,
		tenantClient:   opts.TenantClient,
		logger:         opts.Logger,
		cache:          map[string]cachedTenantTargets{},
		cacheEpoch:     map[string]uint64{},
		backoff:        map[string]targetBackoffEntry{},
	}
}

func TestExporterFlushBatchUsesBatchLoaderFor20Tenants(t *testing.T) {
	t.Parallel()

	var (
		hitMu        sync.Mutex
		tenantHits   = map[string]int{}
		platformHits atomic.Int64
	)
	tenantClient := newInMemoryOTLPClient(func(url string, _ *http.Request) {
		hitMu.Lock()
		tenantHits[url]++
		hitMu.Unlock()
	})
	platformClient := newInMemoryOTLPClient(func(_ string, _ *http.Request) {
		platformHits.Add(1)
	})

	tenantIDs := make([]string, 20)
	for i := range 20 {
		tenantIDs[i] = fmt.Sprintf("tnt_%02d", i+1)
	}

	loader := &fakeBatchLoader{
		batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
			out := make(map[string][]Target, len(ids))
			for _, tid := range ids {
				out[tid] = []Target{{
					ID:           "exp_" + tid,
					Endpoint:     "https://collector.example.com/" + tid,
					ServiceName:  "opengent-gateway",
					ExportTraces: true,
				}}
			}
			return out, nil
		},
	}

	exp := newDirectTestExporter(ExporterOptions{
		PlatformTarget: &Target{
			Endpoint:     "https://platform.example.com",
			ServiceName:  "opengent-gateway",
			ExportTraces: true,
		},
		TenantLoader:   loader,
		PlatformClient: platformClient,
		TenantClient:   tenantClient,
	})

	now := time.Now().UTC()
	var events []LLMSpanEvent
	// Emit 2 events per tenant plus 1 empty-tenant event to verify deduplication.
	events = append(events, LLMSpanEvent{RequestID: "lrq_empty", TenantID: "", Status: "ok", StatusCode: 200, OccurredAt: now})
	for _, tid := range tenantIDs {
		events = append(events,
			LLMSpanEvent{RequestID: "lrq_1_" + tid, TenantID: tid, Status: "ok", StatusCode: 200, OccurredAt: now},
			LLMSpanEvent{RequestID: "lrq_2_" + tid, TenantID: tid, Status: "ok", StatusCode: 200, OccurredAt: now},
		)
	}

	// Flush 1: all 20 cache-missed tenants loaded in 1 batch call.
	exp.flushBatch(events)

	batchCalls, singleCalls := loader.snapshot()
	require.Len(t, batchCalls, 1)
	require.Empty(t, singleCalls)
	require.Equal(t, tenantIDs, batchCalls[0])
	require.Equal(t, int64(1), platformHits.Load())

	hitMu.Lock()
	require.Len(t, tenantHits, 20)
	for _, tid := range tenantIDs {
		require.Equal(t, 1, tenantHits["https://collector.example.com/"+tid+"/v1/traces"])
	}
	hitMu.Unlock()

	// Flush 2 within TTL: 0 loader calls, all 20 served from cache.
	exp.flushBatch(events)
	batchCalls, singleCalls = loader.snapshot()
	require.Len(t, batchCalls, 1)
	require.Empty(t, singleCalls)
	require.Equal(t, int64(2), platformHits.Load())

	// Invalidate 3 tenants -> Flush 3 only batch-loads those 3 missed tenants.
	exp.InvalidateTenant("tnt_03")
	exp.InvalidateTenant("tnt_11")
	exp.InvalidateTenant("tnt_19")
	exp.flushBatch(events)

	batchCalls, singleCalls = loader.snapshot()
	require.Len(t, batchCalls, 2)
	require.Empty(t, singleCalls)
	require.Equal(t, []string{"tnt_03", "tnt_11", "tnt_19"}, batchCalls[1])
}

func TestExporterFlushBatchCachesConfirmedEmptyTenants(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64
	client := newInMemoryOTLPClient(func(_ string, _ *http.Request) { hits.Add(1) })
	loader := &fakeBatchLoader{
		batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
			out := make(map[string][]Target, len(ids))
			for _, tid := range ids {
				if tid == "tnt_active" {
					out[tid] = []Target{{ID: "exp_1", Endpoint: "https://active.example.com", ExportTraces: true}}
				} else {
					out[tid] = nil // Explicitly confirmed empty.
				}
			}
			return out, nil
		},
	}

	exp := newDirectTestExporter(ExporterOptions{
		TenantLoader: loader,
		TenantClient: client,
	})
	now := time.Now().UTC()
	events := []LLMSpanEvent{
		{RequestID: "lrq_1", TenantID: "tnt_empty", Status: "ok", StatusCode: 200, OccurredAt: now},
		{RequestID: "lrq_2", TenantID: "tnt_active", Status: "ok", StatusCode: 200, OccurredAt: now},
	}

	exp.flushBatch(events)
	exp.flushBatch(events)

	batchCalls, singleCalls := loader.snapshot()
	require.Len(t, batchCalls, 1, "confirmed-empty tenant must be cached for TTL")
	require.Empty(t, singleCalls)
	require.Equal(t, int64(2), hits.Load())
}

func TestExporterFlushBatchDoesNotCacheMissingKeysFromIncompleteMap(t *testing.T) {
	t.Parallel()

	var (
		hitMu sync.Mutex
		hits  = map[string]int{}
	)
	client := newInMemoryOTLPClient(func(url string, _ *http.Request) {
		hitMu.Lock()
		hits[url]++
		hitMu.Unlock()
	})

	var attempt atomic.Int32
	loader := &fakeBatchLoader{
		batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
			n := attempt.Add(1)
			out := map[string][]Target{}
			for _, tid := range ids {
				if tid == "tnt_omitted" && n == 1 {
					// Intentionally omit tnt_omitted from the map on attempt 1.
					continue
				}
				out[tid] = []Target{{
					ID:           "exp_" + tid,
					Endpoint:     "https://collector.example.com/" + tid,
					ExportTraces: true,
				}}
			}
			return out, nil
		},
	}

	exp := newDirectTestExporter(ExporterOptions{
		TenantLoader: loader,
		TenantClient: client,
	})
	now := time.Now().UTC()
	events := []LLMSpanEvent{
		{RequestID: "lrq_1", TenantID: "tnt_present", Status: "ok", StatusCode: 200, OccurredAt: now},
		{RequestID: "lrq_2", TenantID: "tnt_omitted", Status: "ok", StatusCode: 200, OccurredAt: now},
	}

	// Flush 1: tnt_present delivered & cached; tnt_omitted omitted from map -> NOT cached as empty.
	exp.flushBatch(events)
	// Flush 2: only tnt_omitted retried, now present & delivered.
	exp.flushBatch(events)

	batchCalls, singleCalls := loader.snapshot()
	require.Empty(t, singleCalls)
	require.Len(t, batchCalls, 2)
	require.Equal(t, []string{"tnt_present", "tnt_omitted"}, batchCalls[0])
	require.Equal(t, []string{"tnt_omitted"}, batchCalls[1])

	hitMu.Lock()
	require.Equal(t, 2, hits["https://collector.example.com/tnt_present/v1/traces"])
	require.Equal(t, 1, hits["https://collector.example.com/tnt_omitted/v1/traces"])
	hitMu.Unlock()
}

func TestExporterFlushBatchErrorFallsBackToPerTenantPreservingHealthy(t *testing.T) {
	t.Parallel()

	var (
		hitMu        sync.Mutex
		tenantHits   = map[string]int{}
		platformHits atomic.Int64
	)
	tenantClient := newInMemoryOTLPClient(func(url string, _ *http.Request) {
		hitMu.Lock()
		tenantHits[url]++
		hitMu.Unlock()
	})
	platformClient := newInMemoryOTLPClient(func(_ string, _ *http.Request) {
		platformHits.Add(1)
	})

	var failBatch atomic.Bool
	loader := &fakeBatchLoader{
		batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
			if failBatch.Load() {
				return nil, errors.New("batch query transient failure")
			}
			out := make(map[string][]Target, len(ids))
			for _, tid := range ids {
				out[tid] = []Target{{
					ID:           "exp_" + tid,
					Endpoint:     "https://collector.example.com/" + tid,
					ExportTraces: true,
				}}
			}
			return out, nil
		},
		singleFn: func(_ context.Context, tid string) ([]Target, error) {
			if tid == "tnt_failing" {
				return nil, errors.New("tenant db error")
			}
			return []Target{{
				ID:           "exp_" + tid,
				Endpoint:     "https://collector.example.com/" + tid,
				ExportTraces: true,
			}}, nil
		},
	}

	exp := newDirectTestExporter(ExporterOptions{
		PlatformTarget: &Target{
			Endpoint:     "https://platform.example.com",
			ServiceName:  "opengent-gateway",
			ExportTraces: true,
		},
		TenantLoader:   loader,
		PlatformClient: platformClient,
		TenantClient:   tenantClient,
	})
	now := time.Now().UTC()

	// Pre-warm tnt_cached before batch errors start.
	exp.flushBatch([]LLMSpanEvent{
		{RequestID: "lrq_warm", TenantID: "tnt_cached", Status: "ok", StatusCode: 200, OccurredAt: now},
	})

	// Trigger batch failure: cached + platform + healthy fallback tenants MUST still flush; failing tenant skipped without caching.
	failBatch.Store(true)
	mixed := []LLMSpanEvent{
		{RequestID: "lrq_c", TenantID: "tnt_cached", Status: "ok", StatusCode: 200, OccurredAt: now},
		{RequestID: "lrq_h1", TenantID: "tnt_healthy_1", Status: "ok", StatusCode: 200, OccurredAt: now},
		{RequestID: "lrq_f", TenantID: "tnt_failing", Status: "ok", StatusCode: 200, OccurredAt: now},
		{RequestID: "lrq_h2", TenantID: "tnt_healthy_2", Status: "ok", StatusCode: 200, OccurredAt: now},
	}
	exp.flushBatch(mixed)

	hitMu.Lock()
	require.Equal(t, 2, tenantHits["https://collector.example.com/tnt_cached/v1/traces"])
	require.Equal(t, 1, tenantHits["https://collector.example.com/tnt_healthy_1/v1/traces"])
	require.Equal(t, 1, tenantHits["https://collector.example.com/tnt_healthy_2/v1/traces"])
	require.Equal(t, 0, tenantHits["https://collector.example.com/tnt_failing/v1/traces"])
	hitMu.Unlock()
	require.Equal(t, int64(2), platformHits.Load())

	// Recover batch loader: ONLY tnt_failing should miss cache and reload; healthy tenants were cached by fallback!
	failBatch.Store(false)
	exp.flushBatch(mixed)

	batchCalls, singleCalls := loader.snapshot()
	require.Equal(t, []string{"tnt_healthy_1", "tnt_failing", "tnt_healthy_2"}, singleCalls)
	require.Len(t, batchCalls, 3)
	require.Equal(t, []string{"tnt_cached"}, batchCalls[0])
	require.Equal(t, []string{"tnt_healthy_1", "tnt_failing", "tnt_healthy_2"}, batchCalls[1])
	require.Equal(t, []string{"tnt_failing"}, batchCalls[2])

	hitMu.Lock()
	require.Equal(t, 1, tenantHits["https://collector.example.com/tnt_failing/v1/traces"])
	hitMu.Unlock()
}

func TestExporterFlushBatchConcurrentInvalidateDoesNotCacheStaleResult(t *testing.T) {
	t.Parallel()

	var (
		hitMu sync.Mutex
		hits  = map[string]int{}
	)
	client := newInMemoryOTLPClient(func(url string, _ *http.Request) {
		hitMu.Lock()
		hits[url]++
		hitMu.Unlock()
	})

	inFlight := make(chan struct{})
	release := make(chan struct{})
	var callNum atomic.Int32

	loader := &fakeBatchLoader{
		batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
			n := callNum.Add(1)
			if n == 1 {
				close(inFlight)
				<-release
				out := make(map[string][]Target, len(ids))
				for _, tid := range ids {
					out[tid] = []Target{{
						ID:           "exp_v1_" + tid,
						Endpoint:     "https://v1.example.com/" + tid,
						ExportTraces: true,
					}}
				}
				return out, nil
			}
			out := make(map[string][]Target, len(ids))
			for _, tid := range ids {
				out[tid] = []Target{{
					ID:           "exp_v2_" + tid,
					Endpoint:     "https://v2.example.com/" + tid,
					ExportTraces: true,
				}}
			}
			return out, nil
		},
	}

	exp := newDirectTestExporter(ExporterOptions{
		TenantLoader: loader,
		TenantClient: client,
	})
	now := time.Now().UTC()
	events := []LLMSpanEvent{
		{RequestID: "lrq_1", TenantID: "tnt_invalidated", Status: "ok", StatusCode: 200, OccurredAt: now},
		{RequestID: "lrq_2", TenantID: "tnt_stable", Status: "ok", StatusCode: 200, OccurredAt: now},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		exp.flushBatch(events)
	}()

	<-inFlight
	exp.InvalidateTenant("tnt_invalidated")
	close(release)
	<-done

	// Next flush must NOT serve stale v1 from cache for tnt_invalidated, while tnt_stable stays cached.
	exp.flushBatch(events)

	batchCalls, singleCalls := loader.snapshot()
	require.Empty(t, singleCalls)
	require.Len(t, batchCalls, 2)
	require.Equal(t, []string{"tnt_invalidated", "tnt_stable"}, batchCalls[0])
	require.Equal(t, []string{"tnt_invalidated"}, batchCalls[1])

	hitMu.Lock()
	require.Equal(t, 1, hits["https://v1.example.com/tnt_invalidated/v1/traces"])
	require.Equal(t, 1, hits["https://v2.example.com/tnt_invalidated/v1/traces"])
	require.Equal(t, 2, hits["https://v1.example.com/tnt_stable/v1/traces"])
	require.Equal(t, 0, hits["https://v2.example.com/tnt_stable/v1/traces"])
	hitMu.Unlock()
}

func TestExporterFlushBatchLegacyNonBatchLoaderStillWorks(t *testing.T) {
	t.Parallel()

	var (
		hitMu sync.Mutex
		hits  = map[string]int{}
	)
	client := newInMemoryOTLPClient(func(url string, _ *http.Request) {
		hitMu.Lock()
		hits[url]++
		hitMu.Unlock()
	})

	loader := &legacyOnlyLoader{
		fn: func(_ context.Context, tid string) ([]Target, error) {
			return []Target{{
				ID:           "exp_" + tid,
				Endpoint:     "https://legacy.example.com/" + tid,
				ExportTraces: true,
			}}, nil
		},
	}
	var _ TenantTargetLoader = loader
	_, isBatch := any(loader).(BatchTenantTargetLoader)
	require.False(t, isBatch, "legacyOnlyLoader must not implement BatchTenantTargetLoader")

	exp := newDirectTestExporter(ExporterOptions{
		TenantLoader: loader,
		TenantClient: client,
	})
	now := time.Now().UTC()
	events := []LLMSpanEvent{
		{RequestID: "lrq_1", TenantID: "tnt_a", Status: "ok", StatusCode: 200, OccurredAt: now},
		{RequestID: "lrq_2", TenantID: "tnt_b", Status: "ok", StatusCode: 200, OccurredAt: now},
		{RequestID: "lrq_3", TenantID: "tnt_a", Status: "ok", StatusCode: 200, OccurredAt: now},
	}

	exp.flushBatch(events)
	exp.flushBatch(events)

	calls := loader.calls()
	slices.Sort(calls)
	require.Equal(t, []string{"tnt_a", "tnt_b"}, calls)

	hitMu.Lock()
	require.Equal(t, 2, hits["https://legacy.example.com/tnt_a/v1/traces"])
	require.Equal(t, 2, hits["https://legacy.example.com/tnt_b/v1/traces"])
	hitMu.Unlock()
}

type benchLegacyLoader struct {
	delay   time.Duration
	targets map[string][]Target
	calls   atomic.Int64
}

func (l *benchLegacyLoader) LoadTenantOTLPTargets(_ context.Context, tenantID string) ([]Target, error) {
	l.calls.Add(1)
	time.Sleep(l.delay)
	return l.targets[tenantID], nil
}

type benchBatchLoader struct {
	delay   time.Duration
	targets map[string][]Target
	calls   atomic.Int64
}

func (l *benchBatchLoader) LoadTenantOTLPTargets(_ context.Context, tenantID string) ([]Target, error) {
	return l.targets[tenantID], nil
}

func (l *benchBatchLoader) LoadTenantsOTLPTargets(_ context.Context, tenantIDs []string) (map[string][]Target, error) {
	l.calls.Add(1)
	time.Sleep(l.delay)
	out := make(map[string][]Target, len(tenantIDs))
	for _, tid := range tenantIDs {
		out[tid] = l.targets[tid]
	}
	return out, nil
}

func BenchmarkExporterFlushBatchOTLP(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	client := newInMemoryOTLPClient(nil)

	now := time.Now().UTC()
	events := make([]LLMSpanEvent, 20)
	targetsByTenant := make(map[string][]Target, 20)
	for i := range 20 {
		tid := fmt.Sprintf("tnt_bench_%02d", i+1)
		events[i] = LLMSpanEvent{
			RequestID:      fmt.Sprintf("lrq_bench_%02d", i+1),
			TenantID:       tid,
			RequestedModel: "gpt-5.2",
			Status:         "ok",
			StatusCode:     200,
			OccurredAt:     now,
		}
		targetsByTenant[tid] = []Target{{
			ID:           "exp_" + tid,
			Endpoint:     "https://collector.example.com/" + tid,
			ServiceName:  "opengent-gateway",
			ExportTraces: true,
		}}
	}

	b.Run("20Tenants_ColdCache/5msRTT", func(b *testing.B) {
		b.Run("Before_LegacyPerTenantLoader_20Calls", func(b *testing.B) {
			loader := &benchLegacyLoader{delay: rttDelay, targets: targetsByTenant}
			exp := newDirectTestExporter(ExporterOptions{
				TenantLoader: loader,
				TenantClient: client,
			})

			b.ResetTimer()
			for range b.N {
				exp.cacheMu.Lock()
				clear(exp.cache)
				exp.cacheMu.Unlock()
				exp.flushBatch(events)
			}
			b.StopTimer()
			b.ReportMetric(float64(loader.calls.Load())/float64(b.N), "loader_calls/op")
		})

		b.Run("After_BatchTenantLoader_1Call", func(b *testing.B) {
			loader := &benchBatchLoader{delay: rttDelay, targets: targetsByTenant}
			exp := newDirectTestExporter(ExporterOptions{
				TenantLoader: loader,
				TenantClient: client,
			})

			b.ResetTimer()
			for range b.N {
				exp.cacheMu.Lock()
				clear(exp.cache)
				exp.cacheMu.Unlock()
				exp.flushBatch(events)
			}
			b.StopTimer()
			b.ReportMetric(float64(loader.calls.Load())/float64(b.N), "loader_calls/op")
		})
	})
}
