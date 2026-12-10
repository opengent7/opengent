package telemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBuildTracesPayloadMetadataOnlyByDefault(t *testing.T) {
	t.Parallel()
	ev := LLMSpanEvent{
		RequestID:           "lrq_123",
		TenantID:            "tnt_1",
		ProjectID:           "prj_1",
		RequestedModel:      "claude-sonnet-4-6",
		ServedModel:         "claude-sonnet-4-6",
		ClientProtocol:      "anthropic",
		Status:              "ok",
		StatusCode:          200,
		LatencyMS:           420,
		InputTokens:         120,
		OutputTokens:        45,
		OccurredAt:          time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
		RequestBodyPreview:  "secret prompt text",
		ResponseBodyPreview: "secret completion text",
	}

	// includeBodies=false MUST NEVER emit prompt/completion previews.
	metaOnly := BuildTracesPayload("opengent-gateway", []LLMSpanEvent{ev}, false)
	rawMeta, err := json.Marshal(metaOnly)
	require.NoError(t, err)
	require.Contains(t, string(rawMeta), "gen_ai.usage.input_tokens")
	require.Contains(t, string(rawMeta), "claude-sonnet-4-6")
	require.NotContains(t, string(rawMeta), "secret prompt text")
	require.NotContains(t, string(rawMeta), "gen_ai.prompt.preview")

	// includeBodies=true emits already-scrubbed previews.
	withBodies := BuildTracesPayload("opengent-gateway", []LLMSpanEvent{ev}, true)
	rawBodies, err := json.Marshal(withBodies)
	require.NoError(t, err)
	require.Contains(t, string(rawBodies), "gen_ai.prompt.preview")
	require.Contains(t, string(rawBodies), "secret prompt text")
}

func TestExporterAsyncBatchFlushAndGracefulClose(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var traceHits, metricHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer otlp-key", r.Header.Get("Authorization"))
		mu.Lock()
		switch r.URL.Path {
		case "/v1/traces":
			traceHits++
		case "/v1/metrics":
			metricHits++
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	exp := NewExporter(ExporterOptions{
		PlatformTarget: &Target{
			Endpoint:      srv.URL,
			ServiceName:   "opengent-test",
			Headers:       map[string]string{"Authorization": "Bearer otlp-key"},
			ExportTraces:  true,
			ExportMetrics: true,
		},
		BatchSize:      10,
		FlushInterval:  time.Minute,
		PlatformClient: srv.Client(),
	})
	require.True(t, exp.Emit(LLMSpanEvent{
		RequestID:      "lrq_1",
		TenantID:       "tnt_1",
		RequestedModel: "gpt-5.2",
		Status:         "ok",
		StatusCode:     200,
		InputTokens:    10,
		OutputTokens:   20,
		LatencyMS:      150,
		OccurredAt:     time.Now().UTC(),
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, traceHits)
	require.Equal(t, 1, metricHits)
}

func TestProbeOTLP(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/traces", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	code, errClass, err := ProbeOTLP(t.Context(), srv.Client(), srv.URL, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, errClass)
}

func TestExporterConcurrentEmitAndCloseNoPanic(t *testing.T) {
	t.Parallel()
	exp := NewExporter(ExporterOptions{
		BatchSize:     32,
		FlushInterval: 10 * time.Millisecond,
	})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				exp.Emit(LLMSpanEvent{
					RequestID:      "",
					TenantID:       "tnt_race",
					RequestedModel: "gpt-5.2",
					Status:         "ok",
					StatusCode:     200,
					InputTokens:    int64(id + i),
					OccurredAt:     time.Now().UTC(),
				})
			}
		}(g)
	}
	time.Sleep(2 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))
	wg.Wait()
	require.False(t, exp.Emit(LLMSpanEvent{TenantID: "tnt_race"}))
}

type stubTenantLoader struct {
	targets map[string][]Target
}

func (l stubTenantLoader) LoadTenantOTLPTargets(_ context.Context, tenantID string) ([]Target, error) {
	return l.targets[tenantID], nil
}

func TestExporterSlowTenantDoesNotBlockFastTenant(t *testing.T) {
	t.Parallel()
	var fastDone atomic.Int64
	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fastDone.Store(time.Now().UnixNano())
		w.WriteHeader(http.StatusOK)
	}))
	defer fastSrv.Close()

	slowRelease := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-slowRelease:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		close(slowRelease)
		slowSrv.Close()
	}()

	exp := NewExporter(ExporterOptions{
		TenantLoader: stubTenantLoader{targets: map[string][]Target{
			"tnt_slow": {{Endpoint: slowSrv.URL, ServiceName: "gw", ExportTraces: true}},
			"tnt_fast": {{Endpoint: fastSrv.URL, ServiceName: "gw", ExportTraces: true}},
		}},
		BatchSize:     2,
		FlushInterval: time.Minute,
		TenantClient:  &http.Client{Timeout: 800 * time.Millisecond},
	})

	start := time.Now()
	exp.Emit(LLMSpanEvent{RequestID: "lrq_slow", TenantID: "tnt_slow", Status: "ok", StatusCode: 200, OccurredAt: start})
	exp.Emit(LLMSpanEvent{RequestID: "lrq_fast", TenantID: "tnt_fast", Status: "ok", StatusCode: 200, OccurredAt: start})

	require.Eventually(t, func() bool { return fastDone.Load() > 0 }, 400*time.Millisecond, 10*time.Millisecond,
		"fast tenant export must complete concurrently without waiting on slow tenant")

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_ = exp.Close(ctx)
}

func TestBuildTracesAndMetricsEdgeCases(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	// 1. Empty RequestID must generate distinct random trace/span IDs.
	p := BuildTracesPayload("opengent-gateway", []LLMSpanEvent{
		{TenantID: "tnt_1", RequestedModel: "gpt-5.2", Status: "failed", StatusCode: 500, OccurredAt: now},
		{TenantID: "tnt_1", RequestedModel: "gpt-5.2", Status: "ok", StatusCode: 200, OccurredAt: now},
	}, false)
	rawTraces, err := json.Marshal(p)
	require.NoError(t, err)
	var tracesDoc struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					TraceID string `json:"traceId"`
					SpanID  string `json:"spanId"`
					Status  struct {
						Code int `json:"code"`
					} `json:"status"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	require.NoError(t, json.Unmarshal(rawTraces, &tracesDoc))
	spans := tracesDoc.ResourceSpans[0].ScopeSpans[0].Spans
	require.Len(t, spans, 2)
	require.NotEqual(t, spans[0].TraceID, spans[1].TraceID)
	require.NotEqual(t, spans[0].SpanID, spans[1].SpanID)
	// Failed span without ErrorClass must still have status code ERROR (2).
	require.Equal(t, 2, spans[0].Status.Code)
	require.Equal(t, 1, spans[1].Status.Code)

	// 2. DELTA metrics must set startTimeUnixNano and aggregate matching attributes per batch.
	m := BuildMetricsPayload("opengent-gateway", []LLMSpanEvent{
		{TenantID: "tnt_1", RequestedModel: "gpt-5.2", ClientProtocol: "openai", Status: "ok", InputTokens: 100, OutputTokens: 50, LatencyMS: 200, OccurredAt: now},
		{TenantID: "tnt_1", RequestedModel: "gpt-5.2", ClientProtocol: "openai", Status: "ok", InputTokens: 40, OutputTokens: 10, LatencyMS: 100, OccurredAt: now.Add(time.Second)},
	})
	rawMetrics, err := json.Marshal(m)
	require.NoError(t, err)
	var metricsDoc struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name string `json:"name"`
					Sum  struct {
						DataPoints []struct {
							StartTimeUnixNano string `json:"startTimeUnixNano"`
							AsInt             string `json:"asInt"`
						} `json:"dataPoints"`
					} `json:"sum"`
				} `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	require.NoError(t, json.Unmarshal(rawMetrics, &metricsDoc))
	metrics := metricsDoc.ResourceMetrics[0].ScopeMetrics[0].Metrics
	require.GreaterOrEqual(t, len(metrics), 2)
	reqMetric := metrics[0]
	require.Equal(t, "opengent.llm.requests", reqMetric.Name)
	require.Len(t, reqMetric.Sum.DataPoints, 1, "identical attributes should aggregate into one batch data point")
	require.Equal(t, "2", reqMetric.Sum.DataPoints[0].AsInt)
	require.NotEmpty(t, reqMetric.Sum.DataPoints[0].StartTimeUnixNano)
}
