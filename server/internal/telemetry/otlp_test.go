package telemetry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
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

	metaOnly := BuildTracesPayload("opengent-gateway", []LLMSpanEvent{ev}, false)
	rawMeta, err := json.Marshal(metaOnly)
	require.NoError(t, err)
	require.Contains(t, string(rawMeta), "gen_ai.usage.input_tokens")
	require.Contains(t, string(rawMeta), "claude-sonnet-4-6")
	require.NotContains(t, string(rawMeta), "secret prompt text")
	require.NotContains(t, string(rawMeta), "gen_ai.prompt.preview")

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
	var (
		deliveredMu     sync.Mutex
		platformTraceID = map[string]int{}
		tenantTraceID   = map[string]int{}
	)
	recordSpans := func(dest map[string]int, r *http.Request) {
		var doc struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []struct {
						TraceID string `json:"traceId"`
					} `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&doc))
		deliveredMu.Lock()
		for _, rs := range doc.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, sp := range ss.Spans {
					dest[sp.TraceID]++
				}
			}
		}
		deliveredMu.Unlock()
	}

	makeRecorderClient := func(dest map[string]int) *http.Client {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				recordSpans(dest, r)
				_ = r.Body.Close()
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("")),
					Header:     make(http.Header),
				}, nil
			}),
		}
	}

	exp := NewExporter(ExporterOptions{
		PlatformTarget: &Target{
			Endpoint:     "https://platform.example.com",
			ServiceName:  "opengent-test",
			ExportTraces: true,
		},
		TenantLoader: stubTenantLoader{targets: map[string][]Target{
			"tnt_race": {{ID: "exp_race", Endpoint: "https://tenant.example.com/tnt_race", ServiceName: "opengent-test", ExportTraces: true}},
		}},
		BatchSize:      32,
		FlushInterval:  5 * time.Millisecond,
		PlatformClient: makeRecorderClient(platformTraceID),
		TenantClient:   makeRecorderClient(tenantTraceID),
	})

	var (
		acceptedMu  sync.Mutex
		acceptedIDs []string
		wg          sync.WaitGroup
	)
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				reqID := fmt.Sprintf("lrq_race_%d_%d", id, i)
				if exp.Emit(LLMSpanEvent{
					RequestID:      reqID,
					TenantID:       "tnt_race",
					RequestedModel: "gpt-5.2",
					Status:         "ok",
					StatusCode:     200,
					InputTokens:    int64(id + i),
					OccurredAt:     time.Now().UTC(),
				}) {
					acceptedMu.Lock()
					acceptedIDs = append(acceptedIDs, reqID)
					acceptedMu.Unlock()
				}
			}
		}(g)
	}
	time.Sleep(1 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))
	wg.Wait()
	require.False(t, exp.Emit(LLMSpanEvent{TenantID: "tnt_race"}))

	require.NotEmpty(t, acceptedIDs)
	deliveredMu.Lock()
	defer deliveredMu.Unlock()
	require.Len(t, platformTraceID, len(acceptedIDs))
	require.Len(t, tenantTraceID, len(acceptedIDs))
	for _, reqID := range acceptedIDs {
		sum := sha256.Sum256([]byte(reqID))
		tid := hex.EncodeToString(sum[:16])
		require.Equal(t, 1, platformTraceID[tid], "platform must deliver accepted event %s exactly once", reqID)
		require.Equal(t, 1, tenantTraceID[tid], "tenant must deliver accepted event %s exactly once", reqID)
	}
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
	var releaseOnce sync.Once
	releaseSlow := func() { releaseOnce.Do(func() { close(slowRelease) }) }
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-slowRelease:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		releaseSlow()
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

	require.Eventually(t, func() bool { return fastDone.Load() > 0 }, 2*time.Second, 10*time.Millisecond,
		"fast tenant export must complete concurrently without waiting on slow tenant")

	releaseSlow()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_ = exp.Close(ctx)
}

func TestBuildTracesAndMetricsEdgeCases(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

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
	require.Equal(t, 2, spans[0].Status.Code)
	require.Equal(t, 1, spans[1].Status.Code)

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

func refKVStr(k, v string) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
}

func refKVInt(k string, v int64) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"intValue": fmt.Sprintf("%d", v)}}
}

func refKVDouble(k string, v float64) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"doubleValue": v}}
}

func refKVBool(k string, v bool) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"boolValue": v}}
}

func buildTracesPayloadRef(serviceName string, events []LLMSpanEvent, includeBodies bool) map[string]any {
	spans := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		end := ev.OccurredAt.UTC()
		dur := time.Duration(ev.LatencyMS) * time.Millisecond
		if dur < 0 {
			dur = 0
		}
		start := end.Add(-dur)
		sum := sha256.Sum256([]byte(ev.RequestID))
		traceID := hex.EncodeToString(sum[:16])
		spanID := hex.EncodeToString(sum[16:24])

		attrs := []map[string]any{
			refKVStr("gen_ai.operation.name", "chat"),
			refKVStr("gen_ai.system", genAISystem(ev.ClientProtocol)),
			refKVStr("gen_ai.request.model", ev.RequestedModel),
			refKVStr("opengent.tenant.id", ev.TenantID),
			refKVStr("opengent.project.id", ev.ProjectID),
			refKVStr("opengent.caller.kind", ev.CallerKind),
			refKVInt("http.response.status_code", int64(ev.StatusCode)),
			refKVInt("server.latency_ms", ev.LatencyMS),
			refKVBool("gen_ai.request.stream", ev.Stream),
		}
		if ev.ServedModel != "" {
			attrs = append(attrs, refKVStr("gen_ai.response.model", ev.ServedModel))
		}
		if ev.RouteGroupID != "" {
			attrs = append(attrs, refKVStr("opengent.route_group.id", ev.RouteGroupID))
		}
		if ev.ProviderID != "" {
			attrs = append(attrs, refKVStr("opengent.provider.id", ev.ProviderID))
		}
		if ev.InputTokens > 0 {
			attrs = append(attrs, refKVInt("gen_ai.usage.input_tokens", ev.InputTokens))
		}
		if ev.OutputTokens > 0 {
			attrs = append(attrs, refKVInt("gen_ai.usage.output_tokens", ev.OutputTokens))
		}
		if ev.CacheReadTokens > 0 {
			attrs = append(attrs, refKVInt("gen_ai.usage.cache_read.input_tokens", ev.CacheReadTokens))
		}
		if ev.CacheWriteTokens > 0 {
			attrs = append(attrs, refKVInt("gen_ai.usage.cache_creation.input_tokens", ev.CacheWriteTokens))
		}
		if ev.ReasoningTokens > 0 {
			attrs = append(attrs, refKVInt("gen_ai.usage.reasoning_tokens", ev.ReasoningTokens))
		}
		if ev.HasFirstByte {
			attrs = append(attrs, refKVDouble("gen_ai.server.time_to_first_token", float64(ev.FirstByteMS)/1000.0))
		}
		if ev.StopReason != "" {
			attrs = append(attrs, refKVStr("gen_ai.response.finish_reason", ev.StopReason))
		}
		if ev.ErrorClass != "" {
			attrs = append(attrs, refKVStr("error.type", ev.ErrorClass))
		}
		if ev.CostAmount != "" {
			attrs = append(attrs, refKVStr("opengent.cost.amount", ev.CostAmount))
		}
		if ev.CostCurrency != "" {
			attrs = append(attrs, refKVStr("opengent.cost.currency", ev.CostCurrency))
		}
		if includeBodies {
			if ev.RequestBodyPreview != "" {
				attrs = append(attrs, refKVStr("gen_ai.prompt.preview", ev.RequestBodyPreview))
			}
			if ev.ResponseBodyPreview != "" {
				attrs = append(attrs, refKVStr("gen_ai.completion.preview", ev.ResponseBodyPreview))
			}
		}

		statusCode := 1
		statusMsg := ev.ErrorClass
		isFailedStatus := ev.Status != "" && ev.Status != "ok" && ev.Status != "succeeded"
		if isFailedStatus || ev.ErrorClass != "" || ev.StatusCode >= 400 {
			statusCode = 2
			if statusMsg == "" && ev.Status != "" {
				statusMsg = ev.Status
			}
		}
		spanName := "chat"
		if ev.RequestedModel != "" {
			spanName = "chat " + ev.RequestedModel
		}
		spans = append(spans, map[string]any{
			"traceId":           traceID,
			"spanId":            spanID,
			"name":              spanName,
			"kind":              3,
			"startTimeUnixNano": fmt.Sprintf("%d", start.UnixNano()),
			"endTimeUnixNano":   fmt.Sprintf("%d", end.UnixNano()),
			"attributes":        attrs,
			"status": map[string]any{
				"code":    statusCode,
				"message": statusMsg,
			},
		})
	}
	return map[string]any{
		"resourceSpans": []map[string]any{
			{
				"resource": map[string]any{
					"attributes": []map[string]any{refKVStr("service.name", serviceName)},
				},
				"scopeSpans": []map[string]any{
					{
						"scope": map[string]any{"name": "opengent.model_gateway", "version": "1.0.0"},
						"spans": spans,
					},
				},
			},
		},
	}
}

func buildMetricsPayloadRef(serviceName string, events []LLMSpanEvent) map[string]any {
	type refBucket struct {
		system      string
		model       string
		tenantID    string
		status      string
		count       int64
		inputTok    int64
		outputTok   int64
		minStart    time.Time
		maxEnd      time.Time
		sumLatencyS float64
	}
	buckets := make(map[string]*refBucket, len(events))
	keys := make([]string, 0, len(events))
	for _, ev := range events {
		end := ev.OccurredAt.UTC()
		dur := time.Duration(ev.LatencyMS) * time.Millisecond
		if dur < 0 {
			dur = 0
		}
		start := end.Add(-dur)
		sys := genAISystem(ev.ClientProtocol)
		k := sys + "\x00" + ev.RequestedModel + "\x00" + ev.TenantID + "\x00" + ev.Status
		b, ok := buckets[k]
		if !ok {
			b = &refBucket{system: sys, model: ev.RequestedModel, tenantID: ev.TenantID, status: ev.Status, minStart: start, maxEnd: end}
			buckets[k] = b
			keys = append(keys, k)
		}
		b.count++
		b.inputTok += ev.InputTokens
		b.outputTok += ev.OutputTokens
		b.sumLatencyS += float64(ev.LatencyMS) / 1000.0
		if start.Before(b.minStart) {
			b.minStart = start
		}
		if end.After(b.maxEnd) {
			b.maxEnd = end
		}
	}
	sort.Strings(keys)

	reqPoints := make([]map[string]any, 0, len(keys))
	tokPoints := make([]map[string]any, 0, len(keys)*2)
	durPoints := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		b := buckets[k]
		startNano := fmt.Sprintf("%d", b.minStart.UnixNano())
		endNano := fmt.Sprintf("%d", b.maxEnd.UnixNano())
		baseAttrs := []map[string]any{
			refKVStr("gen_ai.system", b.system),
			refKVStr("gen_ai.request.model", b.model),
			refKVStr("opengent.tenant.id", b.tenantID),
			refKVStr("opengent.status", b.status),
		}
		reqPoints = append(reqPoints, map[string]any{
			"attributes":        baseAttrs,
			"startTimeUnixNano": startNano,
			"timeUnixNano":      endNano,
			"asInt":             fmt.Sprintf("%d", b.count),
		})
		durPoints = append(durPoints, map[string]any{
			"attributes":   baseAttrs,
			"timeUnixNano": endNano,
			"asDouble":     b.sumLatencyS / float64(b.count),
		})
		if b.inputTok > 0 {
			tokPoints = append(tokPoints, map[string]any{
				"attributes":        append(append([]map[string]any{}, baseAttrs...), refKVStr("gen_ai.token.type", "input")),
				"startTimeUnixNano": startNano,
				"timeUnixNano":      endNano,
				"asInt":             fmt.Sprintf("%d", b.inputTok),
			})
		}
		if b.outputTok > 0 {
			tokPoints = append(tokPoints, map[string]any{
				"attributes":        append(append([]map[string]any{}, baseAttrs...), refKVStr("gen_ai.token.type", "output")),
				"startTimeUnixNano": startNano,
				"timeUnixNano":      endNano,
				"asInt":             fmt.Sprintf("%d", b.outputTok),
			})
		}
	}
	metrics := []map[string]any{
		{
			"name": "opengent.llm.requests",
			"unit": "{request}",
			"sum":  map[string]any{"aggregationTemporality": 1, "isMonotonic": true, "dataPoints": reqPoints},
		},
		{
			"name":  "gen_ai.client.operation.duration",
			"unit":  "s",
			"gauge": map[string]any{"dataPoints": durPoints},
		},
	}
	if len(tokPoints) > 0 {
		metrics = append(metrics, map[string]any{
			"name": "gen_ai.client.token.usage",
			"unit": "{token}",
			"sum":  map[string]any{"aggregationTemporality": 1, "isMonotonic": true, "dataPoints": tokPoints},
		})
	}
	return map[string]any{
		"resourceMetrics": []map[string]any{
			{
				"resource": map[string]any{
					"attributes": []map[string]any{refKVStr("service.name", serviceName)},
				},
				"scopeMetrics": []map[string]any{
					{
						"scope":   map[string]any{"name": "opengent.model_gateway", "version": "1.0.0"},
						"metrics": metrics,
					},
				},
			},
		},
	}
}

func TestBuildTracesAndMetricsEquivalence64And512Spans(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	specialEvents := []LLMSpanEvent{
		{
			RequestID:           "lrq_special_1",
			TenantID:            "tnt_\"quote\"\\slash",
			ProjectID:           "prj_<tag>&\n\r\t\x01",
			CallerKind:          "instance",
			RequestedModel:      "model\u2028\u2029中文🚀",
			ServedModel:         "served\xffbadutf8",
			ClientProtocol:      "anthropic",
			Status:              "failed",
			ErrorClass:          "rate_limited",
			StopReason:          "max_tokens",
			StatusCode:          429,
			Stream:              true,
			LatencyMS:           -5,
			FirstByteMS:         1,
			HasFirstByte:        true,
			InputTokens:         0,
			OutputTokens:        0,
			OccurredAt:          now,
			RequestBodyPreview:  "prompt <script>&\"\\\n\t\x00\u2028\u2029\xff",
			ResponseBodyPreview: "resp\r\nline2",
		},
		{
			RequestID:      strings.Repeat("x", 200),
			TenantID:       "tnt_2",
			ProjectID:      "prj_2",
			RequestedModel: "",
			ClientProtocol: "gemini",
			Status:         "succeeded",
			StatusCode:     200,
			LatencyMS:      0,
			InputTokens:    10,
			OutputTokens:   0,
			OccurredAt:     now.Add(time.Second),
		},
	}

	batches := []struct {
		name          string
		serviceName   string
		events        []LLMSpanEvent
		includeBodies bool
	}{
		{"empty", "opengent-gateway", nil, false},
		{"special_meta_only", "svc\"<>&\n", specialEvents, false},
		{"special_with_bodies", "svc\"<>&\n", specialEvents, true},
		{"batch_64_meta", "opengent-gateway", makeBenchmarkSpanEvents(64), false},
		{"batch_64_bodies", "opengent-gateway", makeBenchmarkSpanEvents(64), true},
		{"batch_512_meta", "opengent-gateway", makeBenchmarkSpanEvents(512), false},
		{"batch_512_bodies", "opengent-gateway", makeBenchmarkSpanEvents(512), true},
	}

	for _, bc := range batches {
		t.Run(bc.name, func(t *testing.T) {
			gotTraceRaw := BuildTracesPayload(bc.serviceName, bc.events, bc.includeBodies)
			require.True(t, json.Valid(gotTraceRaw), "BuildTracesPayload must emit valid JSON")
			refTraceRaw, err := json.Marshal(buildTracesPayloadRef(bc.serviceName, bc.events, bc.includeBodies))
			require.NoError(t, err)

			var gotTraceObj, refTraceObj any
			require.NoError(t, json.Unmarshal(gotTraceRaw, &gotTraceObj))
			require.NoError(t, json.Unmarshal(refTraceRaw, &refTraceObj))
			require.Equal(t, refTraceObj, gotTraceObj, "traces JSON must be semantically identical to reference")

			gotMetricRaw := BuildMetricsPayload(bc.serviceName, bc.events)
			require.True(t, json.Valid(gotMetricRaw), "BuildMetricsPayload must emit valid JSON")
			refMetricRaw, err := json.Marshal(buildMetricsPayloadRef(bc.serviceName, bc.events))
			require.NoError(t, err)

			var gotMetricObj, refMetricObj any
			require.NoError(t, json.Unmarshal(gotMetricRaw, &gotMetricObj))
			require.NoError(t, json.Unmarshal(refMetricRaw, &refMetricObj))
			require.Equal(t, refMetricObj, gotMetricObj, "metrics JSON must be semantically identical to reference")
		})
	}
}

func TestExporterParallelPlatformWorkersBoundedAndDrains(t *testing.T) {
	t.Parallel()

	const (
		totalEvents = 2048
		batchSize   = 64
		rtt         = 40 * time.Millisecond
	)
	var (
		delivered atomic.Int64
		inFlight  atomic.Int64
		peakInFly atomic.Int64
	)
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			spans := countRequestSpans(r)
			cur := inFlight.Add(1)
			for {
				prev := peakInFly.Load()
				if cur <= prev || peakInFly.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			if err := sleepCtx(r.Context(), rtt); err != nil {
				return nil, err
			}
			delivered.Add(spans)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}),
	}

	exp := NewExporter(ExporterOptions{
		PlatformTarget: &Target{
			Endpoint:     "https://platform-parallel.example.com",
			ServiceName:  "opengent-gateway",
			ExportTraces: true,
		},
		BatchSize:      batchSize,
		FlushInterval:  5 * time.Millisecond,
		PlatformClient: client,
	})
	now := time.Now().UTC()
	for i := range totalEvents {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  fmt.Sprintf("lrq_pp_%d", i),
			TenantID:   "tnt_1",
			Status:     "ok",
			StatusCode: 200,
			OccurredAt: now,
		}))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))

	require.Equal(t, int64(totalEvents), delivered.Load())
	require.Equal(t, int64(0), exp.platformDropped.Load())
	require.Greater(t, peakInFly.Load(), int64(1), "platform workers must run in parallel")
	require.LessOrEqual(t, peakInFly.Load(), int64(otlpMaxPlatformWorkers), "platform workers must not exceed cap")

	exp.platformMu.Lock()
	require.Equal(t, 0, exp.platformQ.activeWorkers)
	require.Equal(t, 0, exp.platformQ.queuedEvents)
	exp.platformMu.Unlock()
}

func TestExporterParallelPerTargetWorkersBoundedAndDrains(t *testing.T) {
	t.Parallel()

	const (
		totalEvents = 1024
		batchSize   = 64
		rtt         = 40 * time.Millisecond
	)
	var (
		delivered atomic.Int64
		inFlight  atomic.Int64
		peakInFly atomic.Int64
	)
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			spans := countRequestSpans(r)
			cur := inFlight.Add(1)
			for {
				prev := peakInFly.Load()
				if cur <= prev || peakInFly.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			if err := sleepCtx(r.Context(), rtt); err != nil {
				return nil, err
			}
			delivered.Add(spans)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}),
	}

	exp := NewExporter(ExporterOptions{
		TenantLoader: &staticBatchLoader{targets: map[string][]Target{
			"tnt_hot": {{
				ID:           "exp_hot",
				Endpoint:     "https://hot-tenant.example.com/tnt_hot",
				ServiceName:  "opengent-gateway",
				ExportTraces: true,
			}},
		}},
		BatchSize:     batchSize,
		FlushInterval: 5 * time.Millisecond,
		TenantClient:  client,
	})
	now := time.Now().UTC()
	for i := range totalEvents {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  fmt.Sprintf("lrq_pt_%d", i),
			TenantID:   "tnt_hot",
			Status:     "ok",
			StatusCode: 200,
			OccurredAt: now,
		}))
		if (i+1)%batchSize == 0 {
			time.Sleep(8 * time.Millisecond)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))

	require.Equal(t, int64(totalEvents), delivered.Load())
	require.Equal(t, int64(0), exp.tenantTargetDropped.Load())
	require.Greater(t, peakInFly.Load(), int64(1), "per-target workers must run in parallel")
	require.LessOrEqual(t, peakInFly.Load(), int64(otlpMaxWorkersPerTarget), "per-target workers must not exceed cap")

	exp.targetsMu.Lock()
	require.Empty(t, exp.targets)
	require.Equal(t, 0, exp.activeTenantWorkers)
	exp.targetsMu.Unlock()
}

func TestExporterPerTargetBackoffStopsConcurrentSpawningAndRecovers(t *testing.T) {
	t.Parallel()

	var (
		failMode  atomic.Bool
		attempts  atomic.Int64
		inFlight  atomic.Int64
		peakInFly atomic.Int64
		delivered atomic.Int64
	)
	failMode.Store(true)

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			spans := countRequestSpans(r)
			attempts.Add(1)
			cur := inFlight.Add(1)
			for {
				prev := peakInFly.Load()
				if cur <= prev || peakInFly.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			if err := sleepCtx(r.Context(), 15*time.Millisecond); err != nil {
				return nil, err
			}
			if failMode.Load() {
				return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}
			delivered.Add(spans)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}),
	}

	exp := NewExporter(ExporterOptions{
		TenantLoader: &staticBatchLoader{targets: map[string][]Target{
			"tnt_bo": {{
				ID:           "exp_bo",
				Endpoint:     "https://bo.example.com/tnt_bo",
				ServiceName:  "opengent-gateway",
				ExportTraces: true,
			}},
		}},
		BatchSize:     4,
		FlushInterval: 5 * time.Millisecond,
		TenantClient:  client,
	})
	now := time.Now().UTC()
	key := "tenant:tnt_bo:exp_bo"

	for round := range otlpBackoffThreshold {
		for i := range 4 {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_bo_fail_%d_%d", round, i),
				TenantID:   "tnt_bo",
				OccurredAt: now,
			}))
		}
		wantAttempts := int64(round + 1)
		require.Eventually(t, func() bool {
			return attempts.Load() >= wantAttempts
		}, 2*time.Second, 2*time.Millisecond)
		if round == 0 {
			require.Eventually(t, func() bool {
				capAfter1, skipAfter1 := exp.targetConcurrencyCap(key, time.Now())
				return !skipAfter1 && capAfter1 == 1
			}, 2*time.Second, 2*time.Millisecond, "degraded target with failures > 0 must cap concurrency to 1")
		}
	}

	require.Eventually(t, func() bool {
		return exp.shouldSkipTarget(key, time.Now())
	}, 2*time.Second, 2*time.Millisecond)

	attemptsAtBackoff := attempts.Load()
	for i := range 32 {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  fmt.Sprintf("lrq_bo_skip_%d", i),
			TenantID:   "tnt_bo",
			OccurredAt: now,
		}))
	}
	time.Sleep(40 * time.Millisecond)
	require.Equal(t, attemptsAtBackoff, attempts.Load(), "backed-off target must not spawn workers or send requests")

	failMode.Store(false)
	exp.backoffMu.Lock()
	st := exp.backoff[key]
	st.skipUntil = time.Now().Add(-time.Second)
	exp.backoff[key] = st
	exp.backoffMu.Unlock()

	for i := range 4 {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  fmt.Sprintf("lrq_bo_probe_%d", i),
			TenantID:   "tnt_bo",
			OccurredAt: now,
		}))
	}
	require.Eventually(t, func() bool {
		return delivered.Load() >= 4
	}, 2*time.Second, 2*time.Millisecond)

	require.Eventually(t, func() bool {
		capRecovered, skipRecovered := exp.targetConcurrencyCap(key, time.Now())
		return !skipRecovered && capRecovered == otlpMaxWorkersPerTarget
	}, 2*time.Second, 2*time.Millisecond, "recovered target must regain full per-target concurrency")

	peakInFly.Store(0)
	for i := range 32 {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  fmt.Sprintf("lrq_bo_rec_%d", i),
			TenantID:   "tnt_bo",
			OccurredAt: now,
		}))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))

	require.Equal(t, int64(36), delivered.Load())
	require.Greater(t, peakInFly.Load(), int64(1), "recovered target should scale back up concurrently")
	exp.targetsMu.Lock()
	require.Empty(t, exp.targets)
	require.Equal(t, 0, exp.activeTenantWorkers)
	exp.targetsMu.Unlock()
}

func TestExporterInvalidateTenantCancelsAllConcurrentWorkersAtomically(t *testing.T) {
	t.Parallel()

	var (
		cfgMu          sync.RWMutex
		endpoint       = "https://stale-conc.example.com/tnt_mc"
		staleInFlight  atomic.Int64
		staleCanceled  atomic.Int64
		staleCompleted atomic.Int64
		freshDelivered atomic.Int64
		otherDelivered atomic.Int64
		allInFlight    = make(chan struct{})
		allOnce        sync.Once
	)
	loader := &fakeBatchLoader{
		batchFn: func(_ context.Context, ids []string) (map[string][]Target, error) {
			cfgMu.RLock()
			ep := endpoint
			cfgMu.RUnlock()
			out := make(map[string][]Target, len(ids))
			for _, tid := range ids {
				if tid == "tnt_mc" {
					out[tid] = []Target{{ID: "exp_mc", Endpoint: ep, ExportTraces: true}}
				} else {
					out[tid] = []Target{{ID: "exp_" + tid, Endpoint: "https://other.example.com/" + tid, ExportTraces: true}}
				}
			}
			return out, nil
		},
	}
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			spans := countRequestSpans(r)
			switch r.URL.Host {
			case "stale-conc.example.com":
				if staleInFlight.Add(1) >= int64(otlpMaxWorkersPerTarget) {
					allOnce.Do(func() { close(allInFlight) })
				}
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				select {
				case <-r.Context().Done():
					staleCanceled.Add(1)
					return nil, r.Context().Err()
				case <-timer.C:
					staleCompleted.Add(spans)
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
				}
			case "fresh-conc.example.com":
				freshDelivered.Add(spans)
			default:
				otherDelivered.Add(spans)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}),
	}

	exp := NewExporter(ExporterOptions{
		TenantLoader:  loader,
		BatchSize:     4,
		FlushInterval: 5 * time.Millisecond,
		TenantClient:  client,
	})

	now := time.Now().UTC()
	const staleEvents = (otlpMaxWorkersPerTarget + 2) * 4
	for i := range staleEvents {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  fmt.Sprintf("lrq_mc_stale_%d", i),
			TenantID:   "tnt_mc",
			OccurredAt: now,
		}))
	}
	for i := range 16 {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  fmt.Sprintf("lrq_other_%d", i),
			TenantID:   fmt.Sprintf("tnt_other_%d", i%4),
			OccurredAt: now,
		}))
	}

	select {
	case <-allInFlight:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected %d concurrent workers in flight, observed %d", otlpMaxWorkersPerTarget, staleInFlight.Load())
	}

	require.Eventually(t, func() bool {
		exp.targetsMu.Lock()
		defer exp.targetsMu.Unlock()
		q := exp.targets["tenant:tnt_mc:exp_mc"]
		return q != nil && q.queuedEvents == 8
	}, 2*time.Second, 1*time.Millisecond)

	cfgMu.Lock()
	endpoint = "https://fresh-conc.example.com/tnt_mc"
	cfgMu.Unlock()
	exp.InvalidateTenant("tnt_mc")

	require.Eventually(t, func() bool {
		return staleCanceled.Load() == int64(otlpMaxWorkersPerTarget) && exp.tenantInvalidatedDropped.Load() == int64(staleEvents)
	}, 3*time.Second, 2*time.Millisecond)

	require.Equal(t, int64(0), staleCompleted.Load())
	exp.backoffMu.Lock()
	require.Empty(t, exp.backoff)
	exp.backoffMu.Unlock()

	for i := range 4 {
		require.True(t, exp.Emit(LLMSpanEvent{
			RequestID:  fmt.Sprintf("lrq_mc_fresh_%d", i),
			TenantID:   "tnt_mc",
			OccurredAt: now,
		}))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, exp.Close(ctx))

	require.Equal(t, int64(4), freshDelivered.Load())
	require.Equal(t, int64(16), otherDelivered.Load())
	exp.cancelsMu.Lock()
	require.Empty(t, exp.activeTenantCancels)
	exp.cancelsMu.Unlock()
	exp.targetsMu.Lock()
	require.Empty(t, exp.targets)
	require.Equal(t, 0, exp.activeTenantWorkers)
	exp.targetsMu.Unlock()
}

func TestExporterDegradedTargetNeverExceedsSingleInFlightWorker(t *testing.T) {
	t.Parallel()

	t.Run("mixed_failure_and_success_never_exceeds_single_in_flight_while_degraded", func(t *testing.T) {
		var (
			inFlight          atomic.Int64
			degradedStarts    atomic.Int64
			delivered         atomic.Int64
			reqNum            atomic.Int64
			firstTwoArrived   = make(chan struct{})
			releaseFailReq    = make(chan struct{})
			releaseSuccessReq = make(chan struct{})
			firstTwoOnce      sync.Once
			failReqFinished   = make(chan struct{})
			failReqOnce       sync.Once
		)

		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				n := reqNum.Add(1)
				inFlight.Add(1)
				defer inFlight.Add(-1)

				if n == 1 || n == 2 {
					if inFlight.Load() >= 2 {
						firstTwoOnce.Do(func() { close(firstTwoArrived) })
					}
					if n == 1 {
						<-releaseFailReq
						failReqOnce.Do(func() { close(failReqFinished) })
						return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
					}
					<-releaseSuccessReq
					delivered.Add(spans)
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
				}

				degradedStarts.Add(1)
				if err := sleepCtx(r.Context(), 12*time.Millisecond); err != nil {
					return nil, err
				}
				delivered.Add(spans)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}),
		}

		exp := NewExporter(ExporterOptions{
			TenantLoader: &staticBatchLoader{targets: map[string][]Target{
				"tnt_deg": {{
					ID:           "exp_deg",
					Endpoint:     "https://deg.example.com/tnt_deg",
					ServiceName:  "opengent-gateway",
					ExportTraces: true,
				}},
			}},
			BatchSize:     4,
			FlushInterval: 5 * time.Millisecond,
			TenantClient:  client,
		})
		now := time.Now().UTC()
		key := "tenant:tnt_deg:exp_deg"

		for i := range 8 {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_deg_init_%d", i),
				TenantID:   "tnt_deg",
				OccurredAt: now,
			}))
		}
		select {
		case <-firstTwoArrived:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for initial 2 healthy workers")
		}

		close(releaseFailReq)
		<-failReqFinished
		require.Eventually(t, func() bool {
			capNow, skipNow := exp.targetConcurrencyCap(key, time.Now())
			return !skipNow && capNow == 1
		}, 2*time.Second, 1*time.Millisecond, "first failure must degrade target cap to 1")

		for i := range 32 {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_deg_burst_%d", i),
				TenantID:   "tnt_deg",
				OccurredAt: now,
			}))
		}
		require.Eventually(t, func() bool {
			exp.targetsMu.Lock()
			defer exp.targetsMu.Unlock()
			q := exp.targets[key]
			return q != nil && q.queuedEvents == 32 && q.activeWorkers == 1
		}, 2*time.Second, 1*time.Millisecond, "degraded target must keep queued batches held at 1 active worker while req2 is in flight")
		require.Equal(t, int64(0), degradedStarts.Load(), "no additional worker may start sending while degraded target already has 1 active worker")

		close(releaseSuccessReq)

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(ctx))

		require.Equal(t, int64(36), delivered.Load(), "all non-failed events must be delivered without loss")
		exp.targetsMu.Lock()
		require.Empty(t, exp.targets)
		require.Equal(t, 0, exp.activeTenantWorkers)
		exp.targetsMu.Unlock()
	})

	t.Run("sustained_degraded_target_caps_in_flight_to_one_under_burst", func(t *testing.T) {
		var (
			inFlight     atomic.Int64
			peakInFlight atomic.Int64
			attempts     atomic.Int64
			delivered    atomic.Int64
		)
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				n := attempts.Add(1)
				cur := inFlight.Add(1)
				for {
					prev := peakInFlight.Load()
					if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer inFlight.Add(-1)
				if err := sleepCtx(r.Context(), 15*time.Millisecond); err != nil {
					return nil, err
				}
				if n <= 2 {
					return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
				}
				delivered.Add(spans)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}),
		}

		exp := NewExporter(ExporterOptions{
			TenantLoader: &staticBatchLoader{targets: map[string][]Target{
				"tnt_deg2": {{
					ID:           "exp_deg2",
					Endpoint:     "https://deg2.example.com/tnt_deg2",
					ServiceName:  "opengent-gateway",
					ExportTraces: true,
				}},
			}},
			BatchSize:     4,
			FlushInterval: 5 * time.Millisecond,
			TenantClient:  client,
		})
		now := time.Now().UTC()
		key := "tenant:tnt_deg2:exp_deg2"

		for i := range 4 {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_d2_seed_%d", i),
				TenantID:   "tnt_deg2",
				OccurredAt: now,
			}))
		}
		require.Eventually(t, func() bool {
			capNow, skipNow := exp.targetConcurrencyCap(key, time.Now())
			return !skipNow && capNow == 1
		}, 2*time.Second, 2*time.Millisecond)

		peakInFlight.Store(0)
		for i := range 8 {
			require.True(t, exp.Emit(LLMSpanEvent{
				RequestID:  fmt.Sprintf("lrq_d2_burst_%d", i),
				TenantID:   "tnt_deg2",
				OccurredAt: now,
			}))
		}
		require.Eventually(t, func() bool {
			return attempts.Load() >= 2 && delivered.Load() >= 4
		}, 3*time.Second, 2*time.Millisecond)
		require.Equal(t, int64(1), peakInFlight.Load(), "degraded target with 1-2 failures must never exceed 1 concurrent in-flight HTTP send")

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, exp.Close(ctx))
	})

	t.Run("prepopped_worker_requeues_batch_when_target_degrades_before_send", func(t *testing.T) {
		var delivered atomic.Int64
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				delivered.Add(countRequestSpans(r))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}),
		}
		exp := newDirectTestExporter(ExporterOptions{
			TenantClient: client,
		})
		tgt := Target{ID: "exp_pq", Endpoint: "https://pq.example.com/tnt_pq", ExportTraces: true}
		key := "tenant:tnt_pq:exp_pq"
		q := &targetQueue{
			key:           key,
			tenantID:      "tnt_pq",
			client:        client,
			activeWorkers: 2,
		}
		exp.targets = map[string]*targetQueue{key: q}
		exp.activeTenantWorkers = 2
		exp.backoff[key] = targetBackoffEntry{failures: 1}

		initEvents := makeTestEvents("tnt_pq", 0, 2)
		tailEvents := makeTestEvents("tnt_pq", 2, 2)
		require.Equal(t, 0, q.enqueue(tgt, tailEvents, 0, 64))

		next := exp.drainTenantTargetAndNext(t.Context(), q, tgt, initEvents, 0, true)
		require.Nil(t, next)
		require.Equal(t, int64(0), delivered.Load(), "shed pre-popped worker must not send when activeWorkers > degraded cap")

		exp.targetsMu.Lock()
		require.Equal(t, 1, q.activeWorkers)
		require.Equal(t, 1, exp.activeTenantWorkers)
		require.Equal(t, 4, q.queuedEvents, "pre-popped batch must be prepended back without loss")
		_, evs, _, ok := q.popBatch(4)
		exp.targetsMu.Unlock()
		require.True(t, ok)
		require.Len(t, evs, 4)
		require.Equal(t, "lrq_tnt_pq_0", evs[0].RequestID)
		require.Equal(t, "lrq_tnt_pq_1", evs[1].RequestID)
		require.Equal(t, "lrq_tnt_pq_2", evs[2].RequestID)
		require.Equal(t, "lrq_tnt_pq_3", evs[3].RequestID)
	})
}

func TestExporterSharedTransportKeepAliveAndSSRF(t *testing.T) {
	t.Parallel()

	platformClient := sharedPlatformHTTPClient()
	tenantClient := sharedTenantHTTPClient()
	require.NotSame(t, platformClient, tenantClient)

	for _, tc := range []struct {
		name   string
		client *http.Client
	}{
		{"platform", platformClient},
		{"tenant", tenantClient},
	} {
		v := reflect.ValueOf(tc.client.Transport)
		require.Equal(t, reflect.Pointer, v.Kind(), "%s guarded transport must be pointer", tc.name)
		baseField := v.Elem().FieldByName("base")
		require.True(t, baseField.IsValid() && !baseField.IsNil(), "%s guarded transport must wrap *http.Transport", tc.name)
		maxIdle := int(baseField.Elem().FieldByName("MaxIdleConns").Int())
		maxIdlePerHost := int(baseField.Elem().FieldByName("MaxIdleConnsPerHost").Int())
		require.GreaterOrEqual(t, maxIdle, 256, "%s effective MaxIdleConns", tc.name)
		require.GreaterOrEqual(t, maxIdlePerHost, 64, "%s effective MaxIdleConnsPerHost", tc.name)
	}

	var newConns atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	const waveSize = 16
	for wave := range 2 {
		var wg sync.WaitGroup
		wg.Add(waveSize)
		for range waveSize {
			go func() {
				defer wg.Done()
				_, _, err := ProbeOTLP(t.Context(), platformClient, srv.URL, nil)
				require.NoError(t, err)
			}()
		}
		wg.Wait()
		if wave == 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	require.LessOrEqual(t, newConns.Load(), int64(waveSize),
		"two waves of %d parallel platform probes must reuse keep-alive connections without exceeding %d TCP dials", waveSize, waveSize)

	_, errClass, err := ProbeOTLP(t.Context(), tenantClient, srv.URL, nil)
	require.Error(t, err)
	require.Equal(t, "network_error", errClass)
}
