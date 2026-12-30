package telemetry

import (
	"bytes"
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
)

var benchTraceIDNeedle = []byte(`"traceId"`)

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func countRequestSpans(r *http.Request) int64 {
	if r.Body == nil {
		return 0
	}
	raw, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if !strings.HasSuffix(r.URL.Path, "/v1/traces") {
		return 0
	}
	return int64(bytes.Count(raw, benchTraceIDNeedle))
}

func makeMultiTenantBenchEvents(count, numTenants int, tenantName func(i int) string) []LLMSpanEvent {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	events := make([]LLMSpanEvent, count)
	for i := range count {
		events[i] = LLMSpanEvent{
			RequestID:      fmt.Sprintf("lrq_iso_%d", i),
			TenantID:       tenantName(i % numTenants),
			ProjectID:      "prj_bench",
			CallerKind:     "instance",
			RequestedModel: "gpt-5.2",
			ServedModel:    "gpt-5.2",
			ClientProtocol: "openai",
			Status:         "ok",
			StatusCode:     200,
			LatencyMS:      120,
			InputTokens:    100,
			OutputTokens:   50,
			OccurredAt:     base.Add(time.Duration(i) * time.Millisecond),
		}
	}
	return events
}

type staticBatchLoader struct {
	targets map[string][]Target
}

func (l *staticBatchLoader) LoadTenantOTLPTargets(_ context.Context, tenantID string) ([]Target, error) {
	return l.targets[tenantID], nil
}

func (l *staticBatchLoader) LoadTenantsOTLPTargets(_ context.Context, tenantIDs []string) (map[string][]Target, error) {
	out := make(map[string][]Target, len(tenantIDs))
	for _, tid := range tenantIDs {
		out[tid] = l.targets[tid]
	}
	return out, nil
}

type failingBatchSlowSingleLoader struct {
	targets map[string][]Target
	rtt     time.Duration
}

func (l *failingBatchSlowSingleLoader) LoadTenantsOTLPTargets(_ context.Context, _ []string) (map[string][]Target, error) {
	return nil, errors.New("simulated batch loader failure")
}

func (l *failingBatchSlowSingleLoader) LoadTenantOTLPTargets(ctx context.Context, tenantID string) ([]Target, error) {
	if err := sleepCtx(ctx, l.rtt); err != nil {
		return nil, err
	}
	return l.targets[tenantID], nil
}

func BenchmarkExporter_Normal_50FastTenants_256Events(b *testing.B) {
	const (
		numTenants = 50
		numEvents  = 256
		rtt        = 1 * time.Millisecond
	)
	tenantName := func(i int) string { return fmt.Sprintf("tnt_%02d", i) }
	targets := make(map[string][]Target, numTenants)
	for i := range numTenants {
		tid := tenantName(i)
		targets[tid] = []Target{{
			ID:            "exp_" + tid,
			Endpoint:      "https://collector.example.com/" + tid,
			ServiceName:   "opengent-gateway",
			ExportTraces:  true,
			ExportMetrics: true,
		}}
	}
	loader := &staticBatchLoader{targets: targets}
	events := makeMultiTenantBenchEvents(numEvents, numTenants, tenantName)
	discardLogger := slog.New(slog.DiscardHandler)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var platformSpans, tenantSpans atomic.Int64
		platformClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				if err := sleepCtx(r.Context(), rtt); err != nil {
					return nil, err
				}
				platformSpans.Add(spans)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		tenantClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				if err := sleepCtx(r.Context(), rtt); err != nil {
					return nil, err
				}
				tenantSpans.Add(spans)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{
				Endpoint:      "https://platform.example.com",
				ServiceName:   "opengent-gateway",
				ExportTraces:  true,
				ExportMetrics: true,
			},
			TenantLoader:   loader,
			BatchSize:      64,
			FlushInterval:  time.Minute,
			PlatformClient: platformClient,
			TenantClient:   tenantClient,
			Logger:         discardLogger,
		})
		for i := range events {
			exp.Emit(events[i])
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := exp.Close(closeCtx); err != nil {
			cancel()
			b.Fatalf("Close failed: %v", err)
		}
		cancel()
		if platformSpans.Load() != numEvents || tenantSpans.Load() != numEvents {
			b.Fatalf("unexpected delivery counts: platform=%d tenant=%d want=%d", platformSpans.Load(), tenantSpans.Load(), numEvents)
		}
	}
}

func BenchmarkExporter_Bad_Slow200Tenant_HealthyLatency(b *testing.B) {
	const (
		numTenants = 50
		numEvents  = 256
		slowDelay  = 100 * time.Millisecond
	)
	tenantName := func(i int) string {
		if i == 0 {
			return "tnt_slow"
		}
		return fmt.Sprintf("tnt_fast_%02d", i)
	}
	targets := make(map[string][]Target, numTenants)
	for i := range numTenants {
		tid := tenantName(i)
		targets[tid] = []Target{{
			ID:           "exp_" + tid,
			Endpoint:     "https://collector.example.com/" + tid,
			ServiceName:  "opengent-gateway",
			ExportTraces: true,
		}}
	}
	loader := &staticBatchLoader{targets: targets}
	events := makeMultiTenantBenchEvents(numEvents, numTenants, tenantName)
	var expectedHealthy int64
	for i := range events {
		if events[i].TenantID != "tnt_slow" {
			expectedHealthy++
		}
	}
	discardLogger := slog.New(slog.DiscardHandler)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		var (
			platformSpans atomic.Int64
			healthySpans  atomic.Int64
			doneOnce      sync.Once
			allHealthy    = make(chan struct{})
			releaseSlow   = make(chan struct{})
			slowWG        sync.WaitGroup
		)
		checkDone := func() {
			if platformSpans.Load() >= numEvents && healthySpans.Load() >= expectedHealthy {
				doneOnce.Do(func() { close(allHealthy) })
			}
		}
		platformClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				platformSpans.Add(spans)
				checkDone()
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		tenantClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				if bytes.Contains([]byte(r.URL.Path), []byte("/tnt_slow/")) {
					slowWG.Add(1)
					defer slowWG.Done()
					timer := time.NewTimer(slowDelay)
					defer timer.Stop()
					select {
					case <-timer.C:
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
					case <-releaseSlow:
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				}
				healthySpans.Add(spans)
				checkDone()
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{
				Endpoint:     "https://platform.example.com",
				ServiceName:  "opengent-gateway",
				ExportTraces: true,
			},
			TenantLoader:   loader,
			BatchSize:      64,
			FlushInterval:  time.Minute,
			PlatformClient: platformClient,
			TenantClient:   tenantClient,
			Logger:         discardLogger,
		})

		b.StartTimer()
		for i := range events {
			exp.Emit(events[i])
		}
		select {
		case <-allHealthy:
		case <-time.After(10 * time.Second):
			b.StopTimer()
			close(releaseSlow)
			b.Fatalf("timed out waiting for healthy delivery: platform=%d/%d healthy=%d/%d",
				platformSpans.Load(), numEvents, healthySpans.Load(), expectedHealthy)
		}
		b.StopTimer()

		close(releaseSlow)
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = exp.Close(closeCtx)
		cancel()
		slowWG.Wait()
	}
}

func benchmarkBurst4096Slow200(b *testing.B, batchPause time.Duration) {
	const (
		numTenants = 50
		numEvents  = 4096
		slowDelay  = 100 * time.Millisecond
	)
	tenantName := func(i int) string {
		if i == 0 {
			return "tnt_slow"
		}
		return fmt.Sprintf("tnt_fast_%02d", i)
	}
	targets := make(map[string][]Target, numTenants)
	for i := range numTenants {
		tid := tenantName(i)
		targets[tid] = []Target{{
			ID:           "exp_" + tid,
			Endpoint:     "https://collector.example.com/" + tid,
			ServiceName:  "opengent-gateway",
			ExportTraces: true,
		}}
	}
	loader := &staticBatchLoader{targets: targets}
	events := makeMultiTenantBenchEvents(numEvents, numTenants, tenantName)
	var expectedHealthy int64
	for i := range events {
		if events[i].TenantID != "tnt_slow" {
			expectedHealthy++
		}
	}
	discardLogger := slog.New(slog.DiscardHandler)

	var (
		totalIters         int64
		sumPlatformDropPct float64
		sumHealthyDropPct  float64
		sumEmitDropPct     float64
	)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		var (
			platformSpans atomic.Int64
			healthySpans  atomic.Int64
			releaseSlow   = make(chan struct{})
			slowWG        sync.WaitGroup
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
				if bytes.Contains([]byte(r.URL.Path), []byte("/tnt_slow/")) {
					slowWG.Add(1)
					defer slowWG.Done()
					timer := time.NewTimer(slowDelay)
					defer timer.Stop()
					select {
					case <-timer.C:
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
					case <-releaseSlow:
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				}
				healthySpans.Add(spans)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{
				Endpoint:     "https://platform.example.com",
				ServiceName:  "opengent-gateway",
				ExportTraces: true,
			},
			TenantLoader:   loader,
			BatchSize:      64,
			FlushInterval:  5 * time.Millisecond,
			PlatformClient: platformClient,
			TenantClient:   tenantClient,
			Logger:         discardLogger,
		})

		var acceptedPlatform, acceptedHealthy, emitDropped int64

		b.StartTimer()
		for i := range events {
			if exp.Emit(events[i]) {
				acceptedPlatform++
				if events[i].TenantID != "tnt_slow" {
					acceptedHealthy++
				}
			} else {
				emitDropped++
			}
			if batchPause > 0 && (i+1)%64 == 0 {
				time.Sleep(batchPause)
			}
		}
		deadline := time.Now().Add(15 * time.Second)
		for platformSpans.Load() < acceptedPlatform || healthySpans.Load() < acceptedHealthy {
			if time.Now().After(deadline) {
				b.StopTimer()
				close(releaseSlow)
				closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = exp.Close(closeCtx)
				cancel()
				slowWG.Wait()
				b.Fatalf("timed out waiting for accepted delivery: platform=%d/%d healthy=%d/%d",
					platformSpans.Load(), acceptedPlatform, healthySpans.Load(), acceptedHealthy)
			}
			time.Sleep(500 * time.Microsecond)
		}
		b.StopTimer()

		close(releaseSlow)
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		closeErr := exp.Close(closeCtx)
		cancel()
		slowWG.Wait()
		if closeErr != nil {
			b.Fatalf("Close failed: %v", closeErr)
		}

		platDropPct := 100.0 * float64(numEvents-platformSpans.Load()) / float64(numEvents)
		hlthDropPct := 100.0 * float64(expectedHealthy-healthySpans.Load()) / float64(expectedHealthy)
		emitDropPct := 100.0 * float64(emitDropped) / float64(numEvents)
		totalIters++
		sumPlatformDropPct += platDropPct
		sumHealthyDropPct += hlthDropPct
		sumEmitDropPct += emitDropPct
	}

	if totalIters > 0 {
		b.ReportMetric(sumPlatformDropPct/float64(totalIters), "platform_drop_%")
		b.ReportMetric(sumHealthyDropPct/float64(totalIters), "healthy_drop_%")
		b.ReportMetric(sumEmitDropPct/float64(totalIters), "emit_drop_%")
	}
}

func BenchmarkExporter_Bad_Burst4096_Paced_Slow200(b *testing.B) {
	benchmarkBurst4096Slow200(b, 250*time.Microsecond)
}

func BenchmarkExporter_Bad_Burst4096_Unthrottled_Slow200(b *testing.B) {
	benchmarkBurst4096Slow200(b, 0)
}

func BenchmarkExporter_Bad_TimeoutStorm_16Tenants(b *testing.B) {
	const (
		numTimeout    = 16
		numHealthy    = 34
		numTenants    = numTimeout + numHealthy
		batches       = 3
		batchSize     = 64
		numEvents     = batches * batchSize
		clientTimeout = 80 * time.Millisecond
	)
	tenantName := func(i int) string {
		if i < numTimeout {
			return fmt.Sprintf("tnt_timeout_%02d", i)
		}
		return fmt.Sprintf("tnt_healthy_%02d", i-numTimeout)
	}
	targets := make(map[string][]Target, numTenants)
	for i := range numTenants {
		tid := tenantName(i)
		targets[tid] = []Target{{
			ID:           "exp_" + tid,
			Endpoint:     "https://collector.example.com/" + tid,
			ServiceName:  "opengent-gateway",
			ExportTraces: true,
		}}
	}
	loader := &staticBatchLoader{targets: targets}

	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	events := make([]LLMSpanEvent, 0, numEvents)
	var expectedHealthy int64
	for batchIdx := range batches {
		for i := range batchSize {
			tid := tenantName(i % numTenants)
			if i%numTenants >= numTimeout {
				expectedHealthy++
			}
			events = append(events, LLMSpanEvent{
				RequestID:      fmt.Sprintf("lrq_ts_%d_%d", batchIdx, i),
				TenantID:       tid,
				ProjectID:      "prj_bench",
				CallerKind:     "instance",
				RequestedModel: "gpt-5.2",
				ClientProtocol: "openai",
				Status:         "ok",
				StatusCode:     200,
				LatencyMS:      100,
				OccurredAt:     base.Add(time.Duration(batchIdx*batchSize+i) * time.Millisecond),
			})
		}
	}
	discardLogger := slog.New(slog.DiscardHandler)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		var (
			platformSpans atomic.Int64
			healthySpans  atomic.Int64
			doneOnce      sync.Once
			allHealthy    = make(chan struct{})
			releaseHung   = make(chan struct{})
			hungWG        sync.WaitGroup
		)
		checkDone := func() {
			if platformSpans.Load() >= numEvents && healthySpans.Load() >= expectedHealthy {
				doneOnce.Do(func() { close(allHealthy) })
			}
		}
		platformClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				platformSpans.Add(countRequestSpans(r))
				checkDone()
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		tenantClient := &http.Client{
			Timeout: clientTimeout,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				spans := countRequestSpans(r)
				if bytes.Contains([]byte(r.URL.Path), []byte("/tnt_timeout_")) {
					hungWG.Add(1)
					defer hungWG.Done()
					select {
					case <-r.Context().Done():
						return nil, r.Context().Err()
					case <-releaseHung:
						return nil, context.Canceled
					}
				}
				healthySpans.Add(spans)
				checkDone()
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{
				Endpoint:     "https://platform.example.com",
				ServiceName:  "opengent-gateway",
				ExportTraces: true,
			},
			TenantLoader:   loader,
			BatchSize:      batchSize,
			FlushInterval:  time.Minute,
			PlatformClient: platformClient,
			TenantClient:   tenantClient,
			Logger:         discardLogger,
		})

		b.StartTimer()
		for i := range events {
			exp.Emit(events[i])
		}
		select {
		case <-allHealthy:
		case <-time.After(15 * time.Second):
			b.StopTimer()
			close(releaseHung)
			b.Fatalf("timed out waiting for healthy delivery under timeout storm: platform=%d/%d healthy=%d/%d",
				platformSpans.Load(), numEvents, healthySpans.Load(), expectedHealthy)
		}
		b.StopTimer()

		close(releaseHung)
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = exp.Close(closeCtx)
		cancel()
		hungWG.Wait()
	}
}

func BenchmarkExporter_Bad_CanceledClose_LeakAndLatency(b *testing.B) {
	const (
		stallDur     = 250 * time.Millisecond
		closeTimeout = 10 * time.Millisecond
	)
	discardLogger := slog.New(slog.DiscardHandler)

	var (
		totalIters         int64
		sumActiveAfter5ms  float64
		sumPostCloseDoneMS float64
		sumCloseDurMS      float64
	)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		inFlight := make(chan struct{})
		reqExited := make(chan struct{})
		var inFlightOnce sync.Once
		var activeReqs atomic.Int64

		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = countRequestSpans(r)
				activeReqs.Add(1)
				defer func() {
					activeReqs.Add(-1)
					close(reqExited)
				}()
				inFlightOnce.Do(func() { close(inFlight) })
				timer := time.NewTimer(stallDur)
				defer timer.Stop()
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-timer.C:
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
				}
			}),
		}

		exp := NewExporter(ExporterOptions{
			PlatformTarget: &Target{
				Endpoint:     "https://stalled.example.com",
				ServiceName:  "opengent-gateway",
				ExportTraces: true,
			},
			BatchSize:      1,
			FlushInterval:  time.Minute,
			PlatformClient: client,
			Logger:         discardLogger,
		})
		exp.Emit(LLMSpanEvent{
			RequestID:      "lrq_stall",
			TenantID:       "tnt_stall",
			RequestedModel: "gpt-5.2",
			Status:         "ok",
			StatusCode:     200,
			OccurredAt:     time.Now().UTC(),
		})
		<-inFlight

		b.StartTimer()
		closeStart := time.Now()
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		closeErr := exp.Close(closeCtx)
		cancel()
		closeDur := time.Since(closeStart)
		if !errors.Is(closeErr, context.DeadlineExceeded) {
			b.StopTimer()
			b.Fatalf("expected Close to return context.DeadlineExceeded, got %v", closeErr)
		}

		activeAfter5ms := int64(0)
		postStart := time.Now()
		select {
		case <-reqExited:
			<-exp.done
		case <-time.After(5 * time.Millisecond):
			activeAfter5ms = activeReqs.Load()
			<-reqExited
			<-exp.done
		}
		postCloseDoneDur := time.Since(postStart)
		b.StopTimer()

		totalIters++
		sumActiveAfter5ms += float64(activeAfter5ms)
		sumPostCloseDoneMS += float64(postCloseDoneDur) / float64(time.Millisecond)
		sumCloseDurMS += float64(closeDur) / float64(time.Millisecond)
	}

	if totalIters > 0 {
		b.ReportMetric(sumActiveAfter5ms/float64(totalIters), "active_requests_after_5ms")
		b.ReportMetric(sumPostCloseDoneMS/float64(totalIters), "post_close_done_ms")
		b.ReportMetric(sumCloseDurMS/float64(totalIters), "close_ms")
	}
}

func BenchmarkExporter_Bad_SerialLoaderFallback_64Tenants(b *testing.B) {
	const (
		numTenants = 64
		dbRTT      = 1 * time.Millisecond
	)
	tenantName := func(i int) string { return fmt.Sprintf("tnt_fb_%02d", i) }
	targets := make(map[string][]Target, numTenants)
	for i := range numTenants {
		tid := tenantName(i)
		targets[tid] = []Target{{
			ID:           "exp_" + tid,
			Endpoint:     "https://collector.example.com/" + tid,
			ServiceName:  "opengent-gateway",
			ExportTraces: true,
		}}
	}
	loader := &failingBatchSlowSingleLoader{targets: targets, rtt: dbRTT}
	events := makeMultiTenantBenchEvents(numTenants, numTenants, tenantName)
	discardLogger := slog.New(slog.DiscardHandler)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var delivered atomic.Int64
		tenantClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				delivered.Add(countRequestSpans(r))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
			}),
		}
		exp := NewExporter(ExporterOptions{
			TenantLoader:  loader,
			BatchSize:     numTenants,
			FlushInterval: time.Minute,
			TenantClient:  tenantClient,
			Logger:        discardLogger,
		})
		for i := range events {
			exp.Emit(events[i])
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := exp.Close(closeCtx); err != nil {
			cancel()
			b.Fatalf("Close failed: %v", err)
		}
		cancel()
		if delivered.Load() != numTenants {
			b.Fatalf("unexpected delivered spans: got=%d want=%d", delivered.Load(), numTenants)
		}
	}
}
