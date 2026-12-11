package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
)

const (
	defaultQueueSize      = 2048
	defaultBatchSize      = 64
	defaultFlushInterval  = 5 * time.Second
	otlpHTTPTimeout       = 10 * time.Second
	otlpMaxRespBytes      = 16 << 10
	tenantCacheTTL        = 10 * time.Second
	otlpMaxTargetWorkers  = 8
	otlpBackoffThreshold  = 3
	otlpBackoffDuration   = 30 * time.Second
	otlpBackoffMaxEntries = 1024
)

// LLMSpanEvent holds strictly metadata-only GenAI SemConv fields for OTLP export.
// RequestBodyPreview / ResponseBodyPreview are only exported when BOTH the caller supplied
// already-scrubbed D-129 previews AND the destination explicitly sets IncludeBodies=true.
type LLMSpanEvent struct {
	RequestID           string
	TenantID            string
	ProjectID           string
	UserID              string
	CallerKind          string
	RouteGroupID        string
	ProviderID          string
	RequestedModel      string
	ServedModel         string
	ClientProtocol      string
	Status              string
	ErrorClass          string
	StopReason          string
	StatusCode          int32
	Stream              bool
	LatencyMS           int64
	FirstByteMS         int64
	HasFirstByte        bool
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheWriteTokens    int64
	ReasoningTokens     int64
	CostAmount          string
	CostCurrency        string
	OccurredAt          time.Time
	RequestBodyPreview  string
	ResponseBodyPreview string
}

// Target describes a single OTLP/HTTP JSON export destination (platform or tenant).
type Target struct {
	ID            string
	Endpoint      string
	ServiceName   string
	Headers       map[string]string
	ExportTraces  bool
	ExportMetrics bool
	IncludeBodies bool
	// PublicOnly enforces egress.GuardPublicTransport + no redirects (always true for tenant exporters).
	PublicOnly bool
}

// TenantTargetLoader loads active tenant-scoped OTLP exporters (with decrypted headers and D-129 effective gate).
type TenantTargetLoader interface {
	LoadTenantOTLPTargets(ctx context.Context, tenantID string) ([]Target, error)
}

type ExporterOptions struct {
	PlatformTarget *Target
	TenantLoader   TenantTargetLoader
	BatchSize      int
	FlushInterval  time.Duration
	PlatformClient *http.Client
	TenantClient   *http.Client
	Logger         *slog.Logger
}

type cachedTenantTargets struct {
	targets   []Target
	expiresAt time.Time
}

type targetBackoffEntry struct {
	failures  int
	skipUntil time.Time
}

// Exporter asynchronously batches and exports metadata-level LLM traces & metrics via OTLP/HTTP JSON.
type Exporter struct {
	platformTarget *Target
	tenantLoader   TenantTargetLoader
	batchSize      int
	flushInterval  time.Duration
	platformClient *http.Client
	tenantClient   *http.Client
	logger         *slog.Logger

	closeMu sync.RWMutex
	closed  bool
	ch      chan LLMSpanEvent
	done    chan struct{}
	dropped atomic.Int64

	cacheMu sync.RWMutex
	cache   map[string]cachedTenantTargets

	backoffMu sync.Mutex
	backoff   map[string]targetBackoffEntry
}

var (
	sharedPlatformHTTPClient = sync.OnceValue(func() *http.Client {
		return &http.Client{
			Transport: egress.GuardTransport(nil, nil),
			Timeout:   otlpHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	})
	sharedTenantHTTPClient = sync.OnceValue(func() *http.Client {
		return &http.Client{
			Transport: egress.GuardPublicTransport(nil, nil),
			Timeout:   otlpHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	})
)

func defaultPlatformHTTPClient() *http.Client {
	return sharedPlatformHTTPClient()
}

func defaultTenantHTTPClient() *http.Client {
	return sharedTenantHTTPClient()
}

func NewExporter(opts ExporterOptions) *Exporter {
	bs := opts.BatchSize
	if bs < 1 {
		bs = defaultBatchSize
	}
	fi := opts.FlushInterval
	if fi <= 0 {
		fi = defaultFlushInterval
	}
	pc := opts.PlatformClient
	if pc == nil {
		pc = defaultPlatformHTTPClient()
	}
	tc := opts.TenantClient
	if tc == nil {
		tc = defaultTenantHTTPClient()
	}
	e := &Exporter{
		platformTarget: opts.PlatformTarget,
		tenantLoader:   opts.TenantLoader,
		batchSize:      bs,
		flushInterval:  fi,
		platformClient: pc,
		tenantClient:   tc,
		logger:         opts.Logger,
		ch:             make(chan LLMSpanEvent, defaultQueueSize),
		done:           make(chan struct{}),
		cache:          map[string]cachedTenantTargets{},
		backoff:        map[string]targetBackoffEntry{},
	}
	go e.loop()
	return e
}

// InvalidateTenant clears the in-process cached tenant OTLP targets immediately.
// When the control plane and gateway run in separate processes, remote gateway replicas pick up
// exporter disables/deletes within tenantCacheTTL (10s).
func (e *Exporter) InvalidateTenant(tenantID string) {
	if e == nil || tenantID == "" {
		return
	}
	e.cacheMu.Lock()
	delete(e.cache, tenantID)
	e.cacheMu.Unlock()
}

// Emit enqueues an LLM event without blocking inference. Returns false if the queue is saturated or closed.
func (e *Exporter) Emit(ev LLMSpanEvent) bool {
	if e == nil {
		return false
	}
	if e.platformTarget == nil && e.tenantLoader == nil {
		return false
	}
	// RLock pairs with Close's Lock around close(e.ch) so Emit can never panic with "send on closed channel".
	e.closeMu.RLock()
	defer e.closeMu.RUnlock()
	if e.closed {
		return false
	}
	select {
	case e.ch <- ev:
		return true
	default:
		n := e.dropped.Add(1)
		if e.logger != nil && (n == 1 || n%500 == 0) {
			e.logger.Warn("otlp telemetry queue saturated; dropping metadata event", "dropped_total", n)
		}
		return false
	}
}

// Close flushes pending buffered events up to ctx deadline and stops the background worker.
func (e *Exporter) Close(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.closeMu.Lock()
	if e.closed {
		e.closeMu.Unlock()
		return nil
	}
	e.closed = true
	close(e.ch)
	e.closeMu.Unlock()

	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Exporter) loop() {
	defer close(e.done)
	ticker := time.NewTicker(e.flushInterval)
	defer ticker.Stop()

	batch := make([]LLMSpanEvent, 0, e.batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		cp := make([]LLMSpanEvent, len(batch))
		copy(cp, batch)
		batch = batch[:0]
		e.flushBatch(cp)
	}

	for {
		select {
		case ev, ok := <-e.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, ev)
			if len(batch) >= e.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

type targetDelivery struct {
	key    string
	client *http.Client
	target Target
	events []LLMSpanEvent
	tenant bool
}

func (e *Exporter) shouldSkipTarget(key string, now time.Time) bool {
	e.backoffMu.Lock()
	defer e.backoffMu.Unlock()
	st, ok := e.backoff[key]
	return ok && now.Before(st.skipUntil)
}

func (e *Exporter) recordTargetResult(key string, ok bool, now time.Time) {
	e.backoffMu.Lock()
	defer e.backoffMu.Unlock()
	if ok {
		delete(e.backoff, key)
		return
	}
	if len(e.backoff) >= otlpBackoffMaxEntries {
		for k, v := range e.backoff {
			if !now.Before(v.skipUntil) {
				delete(e.backoff, k)
			}
		}
		if len(e.backoff) >= otlpBackoffMaxEntries {
			clear(e.backoff)
		}
	}
	st := e.backoff[key]
	st.failures++
	if st.failures >= otlpBackoffThreshold {
		st.skipUntil = now.Add(otlpBackoffDuration)
	}
	e.backoff[key] = st
}

func (e *Exporter) flushBatch(events []LLMSpanEvent) {
	var jobs []targetDelivery
	if e.platformTarget != nil {
		jobs = append(jobs, targetDelivery{
			key:    "platform:" + e.platformTarget.Endpoint,
			client: e.platformClient,
			target: *e.platformTarget,
			events: events,
		})
	}
	if e.tenantLoader != nil {
		byTenant := map[string][]LLMSpanEvent{}
		for _, ev := range events {
			if ev.TenantID != "" {
				byTenant[ev.TenantID] = append(byTenant[ev.TenantID], ev)
			}
		}
		loadCtx, loadCancel := context.WithTimeout(context.Background(), otlpHTTPTimeout)
		for tenantID, tEvents := range byTenant {
			targets := e.loadTenantTargets(loadCtx, tenantID)
			for _, tgt := range targets {
				tgtKey := tgt.ID
				if tgtKey == "" {
					tgtKey = tgt.Endpoint
				}
				jobs = append(jobs, targetDelivery{
					key:    "tenant:" + tenantID + ":" + tgtKey,
					client: e.tenantClient,
					target: tgt,
					events: tEvents,
					tenant: true,
				})
			}
		}
		loadCancel()
	}
	if len(jobs) == 0 {
		return
	}

	// Deliver concurrently with an independent timeout per target so one slow endpoint never stalls other tenants.
	sem := make(chan struct{}, otlpMaxTargetWorkers)
	var wg sync.WaitGroup
	for _, job := range jobs {
		if job.tenant && e.shouldSkipTarget(job.key, time.Now()) {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(j targetDelivery) {
			defer wg.Done()
			defer func() { <-sem }()
			tctx, cancel := context.WithTimeout(context.Background(), otlpHTTPTimeout)
			defer cancel()
			ok := e.sendToTarget(tctx, j.client, j.target, j.events)
			if j.tenant {
				e.recordTargetResult(j.key, ok, time.Now())
			}
		}(job)
	}
	wg.Wait()
}

func (e *Exporter) loadTenantTargets(ctx context.Context, tenantID string) []Target {
	now := time.Now()
	e.cacheMu.RLock()
	entry, ok := e.cache[tenantID]
	e.cacheMu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		return entry.targets
	}
	targets, err := e.tenantLoader.LoadTenantOTLPTargets(ctx, tenantID)
	if err != nil {
		if e.logger != nil {
			e.logger.WarnContext(ctx, "load tenant otlp exporters failed", "tenant_id", tenantID, "error", err)
		}
		return nil
	}
	e.cacheMu.Lock()
	e.cache[tenantID] = cachedTenantTargets{targets: targets, expiresAt: now.Add(tenantCacheTTL)}
	e.cacheMu.Unlock()
	return targets
}

func (e *Exporter) sendToTarget(ctx context.Context, client *http.Client, tgt Target, events []LLMSpanEvent) bool {
	base := strings.TrimRight(tgt.Endpoint, "/")
	if base == "" {
		return true
	}
	serviceName := tgt.ServiceName
	if serviceName == "" {
		serviceName = "opengent-gateway"
	}
	allOK := true
	if tgt.ExportTraces {
		payload := BuildTracesPayload(serviceName, events, tgt.IncludeBodies)
		if _, errClass, err := postOTLPJSON(ctx, client, base+"/v1/traces", tgt.Headers, payload); err != nil {
			allOK = false
			if e.logger != nil {
				e.logger.WarnContext(ctx, "otlp trace export failed", "error_class", errClass)
			}
		}
	}
	if tgt.ExportMetrics {
		payload := BuildMetricsPayload(serviceName, events)
		if _, errClass, err := postOTLPJSON(ctx, client, base+"/v1/metrics", tgt.Headers, payload); err != nil {
			allOK = false
			if e.logger != nil {
				e.logger.WarnContext(ctx, "otlp metric export failed", "error_class", errClass)
			}
		}
	}
	return allOK
}

// ProbeOTLP validates connectivity and authentication against an OTLP/HTTP JSON receiver.
func ProbeOTLP(ctx context.Context, client *http.Client, endpoint string, headers map[string]string) (statusCode int, errClass string, err error) {
	if client == nil {
		client = defaultTenantHTTPClient()
	}
	base := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if base == "" {
		return 0, "invalid_config", errors.New("empty OTLP endpoint")
	}
	emptyPayload := map[string]any{"resourceSpans": []any{}}
	return postOTLPJSON(ctx, client, base+"/v1/traces", headers, emptyPayload)
}

func postOTLPJSON(ctx context.Context, client *http.Client, targetURL string, headers map[string]string, payload any) (int, string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, "internal", errors.New("otlp export failed: internal")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(raw))
	if err != nil {
		return 0, "invalid_config", errors.New("otlp export failed: invalid_config")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "OpenGent-OTLP/1.0")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req) //nolint:gosec // Tenant targets use egress.GuardPublicTransport; platform target is operator-configured
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return 0, "timeout", errors.New("otlp export failed: timeout")
		}
		return 0, "network_error", errors.New("otlp export failed: network_error")
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, otlpMaxRespBytes))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, "", nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, "auth", fmt.Errorf("OTLP collector returned HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, "upstream_http", fmt.Errorf("OTLP collector returned HTTP %d", resp.StatusCode)
}

// BuildTracesPayload constructs an OTLP/HTTP JSON ExportTraceServiceRequest using OpenTelemetry GenAI Semantic Conventions.
func BuildTracesPayload(serviceName string, events []LLMSpanEvent, includeBodies bool) map[string]any {
	spans := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		end := ev.OccurredAt.UTC()
		if end.IsZero() {
			end = time.Now().UTC()
		}
		dur := time.Duration(ev.LatencyMS) * time.Millisecond
		if dur < 0 {
			dur = 0
		}
		start := end.Add(-dur)
		traceID, spanID := deterministicIDs(ev.RequestID)

		attrs := []map[string]any{
			kvStr("gen_ai.operation.name", "chat"),
			kvStr("gen_ai.system", genAISystem(ev.ClientProtocol)),
			kvStr("gen_ai.request.model", ev.RequestedModel),
			kvStr("opengent.tenant.id", ev.TenantID),
			kvStr("opengent.project.id", ev.ProjectID),
			kvStr("opengent.caller.kind", ev.CallerKind),
			kvInt("http.response.status_code", int64(ev.StatusCode)),
			kvInt("server.latency_ms", ev.LatencyMS),
			kvBool("gen_ai.request.stream", ev.Stream),
		}
		if ev.ServedModel != "" {
			attrs = append(attrs, kvStr("gen_ai.response.model", ev.ServedModel))
		}
		if ev.RouteGroupID != "" {
			attrs = append(attrs, kvStr("opengent.route_group.id", ev.RouteGroupID))
		}
		if ev.ProviderID != "" {
			attrs = append(attrs, kvStr("opengent.provider.id", ev.ProviderID))
		}
		if ev.InputTokens > 0 {
			attrs = append(attrs, kvInt("gen_ai.usage.input_tokens", ev.InputTokens))
		}
		if ev.OutputTokens > 0 {
			attrs = append(attrs, kvInt("gen_ai.usage.output_tokens", ev.OutputTokens))
		}
		if ev.CacheReadTokens > 0 {
			attrs = append(attrs, kvInt("gen_ai.usage.cache_read.input_tokens", ev.CacheReadTokens))
		}
		if ev.CacheWriteTokens > 0 {
			attrs = append(attrs, kvInt("gen_ai.usage.cache_creation.input_tokens", ev.CacheWriteTokens))
		}
		if ev.ReasoningTokens > 0 {
			attrs = append(attrs, kvInt("gen_ai.usage.reasoning_tokens", ev.ReasoningTokens))
		}
		if ev.HasFirstByte {
			attrs = append(attrs, kvDouble("gen_ai.server.time_to_first_token", float64(ev.FirstByteMS)/1000.0))
		}
		if ev.StopReason != "" {
			attrs = append(attrs, kvStr("gen_ai.response.finish_reason", ev.StopReason))
		}
		if ev.ErrorClass != "" {
			attrs = append(attrs, kvStr("error.type", ev.ErrorClass))
		}
		if ev.CostAmount != "" {
			attrs = append(attrs, kvStr("opengent.cost.amount", ev.CostAmount))
		}
		if ev.CostCurrency != "" {
			attrs = append(attrs, kvStr("opengent.cost.currency", ev.CostCurrency))
		}
		// D-105 / D-129: body previews are NEVER included unless both pre-scrubbed by D-129 and enabled on exporter.
		if includeBodies {
			if ev.RequestBodyPreview != "" {
				attrs = append(attrs, kvStr("gen_ai.prompt.preview", ev.RequestBodyPreview))
			}
			if ev.ResponseBodyPreview != "" {
				attrs = append(attrs, kvStr("gen_ai.completion.preview", ev.ResponseBodyPreview))
			}
		}

		statusCode := 1 // STATUS_CODE_OK
		statusMsg := ev.ErrorClass
		isFailedStatus := ev.Status != "" && ev.Status != "ok" && ev.Status != "succeeded"
		if isFailedStatus || ev.ErrorClass != "" || ev.StatusCode >= 400 {
			statusCode = 2 // STATUS_CODE_ERROR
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
			"kind":              3, // SPAN_KIND_CLIENT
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
					"attributes": []map[string]any{
						kvStr("service.name", serviceName),
					},
				},
				"scopeSpans": []map[string]any{
					{
						"scope": map[string]any{
							"name":    "opengent.model_gateway",
							"version": "1.0.0",
						},
						"spans": spans,
					},
				},
			},
		},
	}
}

type metricBucket struct {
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

// BuildMetricsPayload constructs an OTLP/HTTP JSON ExportMetricsServiceRequest with GenAI token and request metrics.
// Aggregates identical attribute sets per batch and sets startTimeUnixNano on DELTA sums for strict OTLP spec compliance.
func BuildMetricsPayload(serviceName string, events []LLMSpanEvent) map[string]any {
	buckets := make(map[string]*metricBucket, len(events))
	keys := make([]string, 0, len(events))
	for _, ev := range events {
		end := ev.OccurredAt.UTC()
		if end.IsZero() {
			end = time.Now().UTC()
		}
		dur := time.Duration(ev.LatencyMS) * time.Millisecond
		if dur < 0 {
			dur = 0
		}
		start := end.Add(-dur)
		sys := genAISystem(ev.ClientProtocol)
		k := sys + "\x00" + ev.RequestedModel + "\x00" + ev.TenantID + "\x00" + ev.Status
		b, ok := buckets[k]
		if !ok {
			b = &metricBucket{
				system:   sys,
				model:    ev.RequestedModel,
				tenantID: ev.TenantID,
				status:   ev.Status,
				minStart: start,
				maxEnd:   end,
			}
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
			kvStr("gen_ai.system", b.system),
			kvStr("gen_ai.request.model", b.model),
			kvStr("opengent.tenant.id", b.tenantID),
			kvStr("opengent.status", b.status),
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
				"attributes":        append(append([]map[string]any{}, baseAttrs...), kvStr("gen_ai.token.type", "input")),
				"startTimeUnixNano": startNano,
				"timeUnixNano":      endNano,
				"asInt":             fmt.Sprintf("%d", b.inputTok),
			})
		}
		if b.outputTok > 0 {
			tokPoints = append(tokPoints, map[string]any{
				"attributes":        append(append([]map[string]any{}, baseAttrs...), kvStr("gen_ai.token.type", "output")),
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
			"sum": map[string]any{
				"aggregationTemporality": 1, // DELTA
				"isMonotonic":            true,
				"dataPoints":             reqPoints,
			},
		},
		{
			"name": "gen_ai.client.operation.duration",
			"unit": "s",
			"gauge": map[string]any{
				"dataPoints": durPoints,
			},
		},
	}
	if len(tokPoints) > 0 {
		metrics = append(metrics, map[string]any{
			"name": "gen_ai.client.token.usage",
			"unit": "{token}",
			"sum": map[string]any{
				"aggregationTemporality": 1,
				"isMonotonic":            true,
				"dataPoints":             tokPoints,
			},
		})
	}

	return map[string]any{
		"resourceMetrics": []map[string]any{
			{
				"resource": map[string]any{
					"attributes": []map[string]any{
						kvStr("service.name", serviceName),
					},
				},
				"scopeMetrics": []map[string]any{
					{
						"scope": map[string]any{
							"name":    "opengent.model_gateway",
							"version": "1.0.0",
						},
						"metrics": metrics,
					},
				},
			},
		},
	}
}

func deterministicIDs(requestID string) (traceID, spanID string) {
	if strings.TrimSpace(requestID) == "" {
		var rnd [24]byte
		_, _ = rand.Read(rnd[:])
		return hex.EncodeToString(rnd[:16]), hex.EncodeToString(rnd[16:24])
	}
	sum := sha256.Sum256([]byte(requestID))
	traceID = hex.EncodeToString(sum[:16])
	spanID = hex.EncodeToString(sum[16:24])
	return traceID, spanID
}

func genAISystem(clientProtocol string) string {
	switch strings.ToLower(strings.TrimSpace(clientProtocol)) {
	case "anthropic", "messages":
		return "anthropic"
	case "openai", "chat_completions", "responses":
		return "openai"
	case "gemini":
		return "gcp.vertex_ai"
	default:
		return "opengent"
	}
}

func kvStr(k, v string) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
}

func kvInt(k string, v int64) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"intValue": fmt.Sprintf("%d", v)}}
}

func kvDouble(k string, v float64) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"doubleValue": v}}
}

func kvBool(k string, v bool) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"boolValue": v}}
}
