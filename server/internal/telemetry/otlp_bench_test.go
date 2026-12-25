package telemetry

import (
	"encoding/json"
	"strconv"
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

func BenchmarkBuildTracesPayload_64Spans(b *testing.B) {
	events := makeBenchmarkSpanEvents(64)
	b.ReportAllocs()
	for b.Loop() {
		p := BuildTracesPayload("opengent-gateway", events, false)
		raw, err := json.Marshal(p)
		if err != nil || len(raw) == 0 {
			b.Fatalf("marshal traces failed: err=%v len=%d", err, len(raw))
		}
	}
}

func BenchmarkBuildTracesPayload_512Spans(b *testing.B) {
	events := makeBenchmarkSpanEvents(512)
	b.ReportAllocs()
	for b.Loop() {
		p := BuildTracesPayload("opengent-gateway", events, false)
		raw, err := json.Marshal(p)
		if err != nil || len(raw) == 0 {
			b.Fatalf("marshal traces failed: err=%v len=%d", err, len(raw))
		}
	}
}

func BenchmarkBuildMetricsPayload_64Spans(b *testing.B) {
	events := makeBenchmarkSpanEvents(64)
	b.ReportAllocs()
	for b.Loop() {
		p := BuildMetricsPayload("opengent-gateway", events)
		raw, err := json.Marshal(p)
		if err != nil || len(raw) == 0 {
			b.Fatalf("marshal metrics failed: err=%v len=%d", err, len(raw))
		}
	}
}

func BenchmarkBuildMetricsPayload_512Spans(b *testing.B) {
	events := makeBenchmarkSpanEvents(512)
	b.ReportAllocs()
	for b.Loop() {
		p := BuildMetricsPayload("opengent-gateway", events)
		raw, err := json.Marshal(p)
		if err != nil || len(raw) == 0 {
			b.Fatalf("marshal metrics failed: err=%v len=%d", err, len(raw))
		}
	}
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
