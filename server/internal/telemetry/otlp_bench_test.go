package telemetry

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func makeBenchmarkSpanEvents(n int) []LLMSpanEvent {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	protocols := []string{"openai", "anthropic", "gemini", "other"}
	models := []string{"gpt-5.2", "claude-sonnet-4-6", "gemini-2.5-pro", "custom-model"}
	events := make([]LLMSpanEvent, n)
	for i := range n {
		p := protocols[i%len(protocols)]
		m := models[i%len(models)]
		status := "ok"
		statusCode := int32(200)
		errClass := ""
		if i%17 == 0 {
			status = "failed"
			statusCode = 502
			errClass = "upstream_5xx"
		}
		events[i] = LLMSpanEvent{
			RequestID:           "lrq_bench_" + strconv.Itoa(i),
			TenantID:            "tnt_" + strconv.Itoa(i%4),
			ProjectID:           "prj_" + strconv.Itoa(i%8),
			UserID:              "usr_" + strconv.Itoa(i%16),
			CallerKind:          "instance",
			RouteGroupID:        "rg_default",
			ProviderID:          "prv_" + p,
			RequestedModel:      m,
			ServedModel:         m,
			ClientProtocol:      p,
			Status:              status,
			ErrorClass:          errClass,
			StopReason:          "end_turn",
			StatusCode:          statusCode,
			Stream:              i%2 == 0,
			LatencyMS:           int64(120 + (i%50)*10),
			FirstByteMS:         int64(45 + (i % 30)),
			HasFirstByte:        true,
			InputTokens:         int64(500 + i*3),
			OutputTokens:        int64(150 + i),
			CacheReadTokens:     int64((i % 5) * 100),
			CacheWriteTokens:    int64((i % 3) * 50),
			ReasoningTokens:     int64((i % 4) * 25),
			CostAmount:          "0.00425",
			CostCurrency:        "USD",
			OccurredAt:          base.Add(time.Duration(i) * 10 * time.Millisecond),
			RequestBodyPreview:  `{"messages":[{"role":"user","content":"hello <world> & \"test\""}]}`,
			ResponseBodyPreview: `{"content":"response text\nline 2"}`,
		}
	}
	return events
}

func BenchmarkBuildTracesPayload_64Spans_Direct(b *testing.B) {
	events := makeBenchmarkSpanEvents(64)
	b.ReportAllocs()
	for b.Loop() {
		raw := BuildTracesPayload("opengent-gateway", events, false)
		if len(raw) == 0 {
			b.Fatal("empty traces payload")
		}
	}
}

func BenchmarkBuildTracesPayload_512Spans_Direct(b *testing.B) {
	events := makeBenchmarkSpanEvents(512)
	b.ReportAllocs()
	for b.Loop() {
		raw := BuildTracesPayload("opengent-gateway", events, false)
		if len(raw) == 0 {
			b.Fatal("empty traces payload")
		}
	}
}

func BenchmarkBuildMetricsPayload_64Spans_Direct(b *testing.B) {
	events := makeBenchmarkSpanEvents(64)
	b.ReportAllocs()
	for b.Loop() {
		raw := BuildMetricsPayload("opengent-gateway", events)
		if len(raw) == 0 {
			b.Fatal("empty metrics payload")
		}
	}
}

func BenchmarkBuildMetricsPayload_512Spans_Direct(b *testing.B) {
	events := makeBenchmarkSpanEvents(512)
	b.ReportAllocs()
	for b.Loop() {
		raw := BuildMetricsPayload("opengent-gateway", events)
		if len(raw) == 0 {
			b.Fatal("empty metrics payload")
		}
	}
}

func benchmarkOTLPWAN(b *testing.B, mode string, totalEvents int, rtt time.Duration, pacePer64 time.Duration) {
	b.Helper()
	discardLogger := slog.New(slog.DiscardHandler)
	var (
		totalIters      int64
		sumThroughput   float64
		sumDropPct      float64
		sumPeakInFlight float64
	)

	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		var (
			delivered atomic.Int64
			inFlight  atomic.Int64
			peakInFly atomic.Int64
		)
		makeClient := func() *http.Client {
			return &http.Client{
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
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
				}),
			}
		}

		opts := ExporterOptions{
			BatchSize:     64,
			FlushInterval: 5 * time.Millisecond,
			Logger:        discardLogger,
		}
		if mode == "platform" {
			opts.PlatformTarget = &Target{
				Endpoint:     "https://platform-wan.example.com",
				ServiceName:  "opengent-gateway",
				ExportTraces: true,
			}
			opts.PlatformClient = makeClient()
		} else {
			opts.TenantLoader = &staticBatchLoader{targets: map[string][]Target{
				"tnt_busy": {{
					ID:           "exp_busy",
					Endpoint:     "https://tenant-wan.example.com/tnt_busy",
					ServiceName:  "opengent-gateway",
					ExportTraces: true,
				}},
			}}
			opts.TenantClient = makeClient()
		}
		exp := NewExporter(opts)
		now := time.Now().UTC()

		b.StartTimer()
		t0 := time.Now()
		for i := range totalEvents {
			exp.Emit(LLMSpanEvent{
				RequestID:      fmt.Sprintf("lrq_wan_%s_%d", mode, i),
				TenantID:       "tnt_busy",
				ProjectID:      "prj_1",
				RequestedModel: "gpt-5.2",
				ClientProtocol: "openai",
				Status:         "ok",
				StatusCode:     200,
				LatencyMS:      120,
				InputTokens:    100,
				OutputTokens:   50,
				OccurredAt:     now,
			})
			if pacePer64 > 0 && (i+1)%64 == 0 {
				time.Sleep(pacePer64)
			}
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := exp.Close(closeCtx)
		cancel()
		elapsed := time.Since(t0)
		b.StopTimer()
		if err != nil {
			b.Fatalf("Close failed: %v", err)
		}

		del := delivered.Load()
		sumThroughput += float64(del) / elapsed.Seconds()
		sumDropPct += 100.0 * float64(int64(totalEvents)-del) / float64(totalEvents)
		sumPeakInFlight += float64(peakInFly.Load())
		totalIters++
	}

	if totalIters > 0 {
		b.ReportMetric(sumThroughput/float64(totalIters), "spans/s")
		b.ReportMetric(sumDropPct/float64(totalIters), "drop_%")
		b.ReportMetric(sumPeakInFlight/float64(totalIters), "peak_in_flight")
	}
}

func BenchmarkExporter_WAN_Platform_2048_100ms(b *testing.B) {
	benchmarkOTLPWAN(b, "platform", 2048, 100*time.Millisecond, 0)
}

func BenchmarkExporter_WAN_Platform_4096_200ms(b *testing.B) {
	benchmarkOTLPWAN(b, "platform", 4096, 200*time.Millisecond, 10*time.Millisecond)
}

func BenchmarkExporter_WAN_SingleTenant_2048_100ms(b *testing.B) {
	benchmarkOTLPWAN(b, "tenant", 2048, 100*time.Millisecond, 0)
}

func BenchmarkExporter_WAN_SingleTenant_4096_100ms_Paced(b *testing.B) {
	benchmarkOTLPWAN(b, "tenant", 4096, 100*time.Millisecond, 15*time.Millisecond)
}
