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
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/egress"
)

const (
	defaultQueueSize         = 2048
	defaultBatchSize         = 64
	defaultFlushInterval     = 5 * time.Second
	otlpHTTPTimeout          = 10 * time.Second
	otlpMaxRespBytes         = 16 << 10
	tenantCacheTTL           = 10 * time.Second
	otlpMaxTargetWorkers     = 8
	otlpBackoffThreshold     = 3
	otlpBackoffDuration      = 30 * time.Second
	otlpBackoffMaxEntries    = 1024
	otlpCacheEpochMaxEntries = 4096
)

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

type Target struct {
	ID            string
	Endpoint      string
	ServiceName   string
	Headers       map[string]string
	ExportTraces  bool
	ExportMetrics bool
	IncludeBodies bool
}

type TenantTargetLoader interface {
	LoadTenantOTLPTargets(ctx context.Context, tenantID string) ([]Target, error)
}

type BatchTenantTargetLoader interface {
	LoadTenantsOTLPTargets(ctx context.Context, tenantIDs []string) (map[string][]Target, error)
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

	cacheMu        sync.RWMutex
	cache          map[string]cachedTenantTargets
	cacheEpoch     map[string]uint64
	cacheEpochBase uint64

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
		pc = sharedPlatformHTTPClient()
	}
	tc := opts.TenantClient
	if tc == nil {
		tc = sharedTenantHTTPClient()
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
		cacheEpoch:     map[string]uint64{},
		backoff:        map[string]targetBackoffEntry{},
	}
	go e.loop()
	return e
}

func (e *Exporter) tenantEpochLocked(tenantID string) uint64 {
	if v, ok := e.cacheEpoch[tenantID]; ok && v > e.cacheEpochBase {
		return v
	}
	return e.cacheEpochBase
}

func (e *Exporter) InvalidateTenant(tenantID string) {
	if e == nil || tenantID == "" {
		return
	}
	e.cacheMu.Lock()
	delete(e.cache, tenantID)
	if e.cacheEpoch == nil {
		e.cacheEpoch = map[string]uint64{}
	}
	next := e.tenantEpochLocked(tenantID) + 1
	if len(e.cacheEpoch) >= otlpCacheEpochMaxEntries {
		for _, v := range e.cacheEpoch {
			if v > e.cacheEpochBase {
				e.cacheEpochBase = v
			}
		}
		if next > e.cacheEpochBase {
			e.cacheEpochBase = next
		}
		clear(e.cacheEpoch)
	} else {
		e.cacheEpoch[tenantID] = next
	}
	e.cacheMu.Unlock()
}

func (e *Exporter) Emit(ev LLMSpanEvent) bool {
	if e == nil {
		return false
	}
	if e.platformTarget == nil && e.tenantLoader == nil {
		return false
	}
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
		var tenantOrder []string
		for _, ev := range events {
			if ev.TenantID == "" {
				continue
			}
			if _, exists := byTenant[ev.TenantID]; !exists {
				tenantOrder = append(tenantOrder, ev.TenantID)
			}
			byTenant[ev.TenantID] = append(byTenant[ev.TenantID], ev)
		}
		if len(tenantOrder) > 0 {
			loadCtx, loadCancel := context.WithTimeout(context.Background(), otlpHTTPTimeout)
			targetsByTenant := e.resolveTenantTargets(loadCtx, tenantOrder)
			loadCancel()
			for _, tenantID := range tenantOrder {
				tEvents := byTenant[tenantID]
				for _, tgt := range targetsByTenant[tenantID] {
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
		}
	}
	if len(jobs) == 0 {
		return
	}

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

func (e *Exporter) resolveTenantTargets(ctx context.Context, tenantIDs []string) map[string][]Target {
	resolved := make(map[string][]Target, len(tenantIDs))
	var (
		missed      []string
		missedEpoch map[string]uint64
	)

	now := time.Now()
	e.cacheMu.RLock()
	for _, tenantID := range tenantIDs {
		if tenantID == "" {
			continue
		}
		if _, done := resolved[tenantID]; done {
			continue
		}
		if entry, ok := e.cache[tenantID]; ok && now.Before(entry.expiresAt) {
			resolved[tenantID] = entry.targets
			continue
		}
		if missedEpoch == nil {
			missedEpoch = make(map[string]uint64, len(tenantIDs))
		}
		if _, queued := missedEpoch[tenantID]; queued {
			continue
		}
		missed = append(missed, tenantID)
		missedEpoch[tenantID] = e.tenantEpochLocked(tenantID)
	}
	e.cacheMu.RUnlock()

	if len(missed) == 0 {
		return resolved
	}

	if batchLoader, ok := e.tenantLoader.(BatchTenantTargetLoader); ok {
		loaded, err := batchLoader.LoadTenantsOTLPTargets(ctx, missed)
		if err == nil {
			expiresAt := now.Add(tenantCacheTTL)
			e.cacheMu.Lock()
			if e.cache == nil {
				e.cache = map[string]cachedTenantTargets{}
			}
			for _, tenantID := range missed {
				targets, present := loaded[tenantID]
				if !present {
					continue
				}
				resolved[tenantID] = targets
				if e.tenantEpochLocked(tenantID) == missedEpoch[tenantID] {
					e.cache[tenantID] = cachedTenantTargets{targets: targets, expiresAt: expiresAt}
				}
			}
			e.cacheMu.Unlock()
			return resolved
		}
		if e.logger != nil {
			e.logger.WarnContext(ctx, "batch load tenant otlp exporters failed; falling back to per-tenant load", "tenant_count", len(missed), "error", err)
		}
	}

	for _, tenantID := range missed {
		resolved[tenantID] = e.loadTenantTargets(ctx, tenantID)
	}
	return resolved
}

func (e *Exporter) loadTenantTargets(ctx context.Context, tenantID string) []Target {
	now := time.Now()
	e.cacheMu.RLock()
	entry, ok := e.cache[tenantID]
	epoch := e.tenantEpochLocked(tenantID)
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
	if e.cache == nil {
		e.cache = map[string]cachedTenantTargets{}
	}
	if e.tenantEpochLocked(tenantID) == epoch {
		e.cache[tenantID] = cachedTenantTargets{targets: targets, expiresAt: now.Add(tenantCacheTTL)}
	}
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

func ProbeOTLP(ctx context.Context, client *http.Client, endpoint string, headers map[string]string) (statusCode int, errClass string, err error) {
	if client == nil {
		client = sharedTenantHTTPClient()
	}
	base := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if base == "" {
		return 0, "invalid_config", errors.New("empty OTLP endpoint")
	}
	return postOTLPJSON(ctx, client, base+"/v1/traces", headers, json.RawMessage(`{"resourceSpans":[]}`))
}

func postOTLPJSON(ctx context.Context, client *http.Client, targetURL string, headers map[string]string, payload any) (int, string, error) {
	var (
		raw []byte
		err error
	)
	if prebuilt, ok := payload.(json.RawMessage); ok {
		raw = prebuilt
	} else {
		raw, err = json.Marshal(payload)
		if err != nil {
			return 0, "internal", errors.New("otlp export failed: internal")
		}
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

func BuildTracesPayload(serviceName string, events []LLMSpanEvent, includeBodies bool) json.RawMessage {
	buf := make([]byte, 0, 256+len(events)*2048)
	buf = append(buf, `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":`...)
	buf = appendJSONString(buf, serviceName)
	buf = append(buf, `}}]},"scopeSpans":[{"scope":{"name":"opengent.model_gateway","version":"1.0.0"},"spans":[`...)

	var (
		now     time.Time
		traceID [32]byte
		spanID  [16]byte
	)
	for i := range events {
		ev := &events[i]
		if i > 0 {
			buf = append(buf, ',')
		}
		end := ev.OccurredAt.UTC()
		if end.IsZero() {
			if now.IsZero() {
				now = time.Now().UTC()
			}
			end = now
		}
		dur := time.Duration(ev.LatencyMS) * time.Millisecond
		if dur < 0 {
			dur = 0
		}
		start := end.Add(-dur)
		fillDeterministicIDs(ev.RequestID, &traceID, &spanID)

		statusCode := 1
		statusMsg := ev.ErrorClass
		isFailedStatus := ev.Status != "" && ev.Status != "ok" && ev.Status != "succeeded"
		if isFailedStatus || ev.ErrorClass != "" || ev.StatusCode >= 400 {
			statusCode = 2
			if statusMsg == "" && ev.Status != "" {
				statusMsg = ev.Status
			}
		}

		buf = append(buf, `{"traceId":"`...)
		buf = append(buf, traceID[:]...)
		buf = append(buf, `","spanId":"`...)
		buf = append(buf, spanID[:]...)
		buf = append(buf, `","name":`...)
		if ev.RequestedModel != "" {
			buf = appendJSONPrefixedString(buf, "chat ", ev.RequestedModel)
		} else {
			buf = append(buf, `"chat"`...)
		}
		buf = append(buf, `,"kind":3,"startTimeUnixNano":"`...)
		buf = strconv.AppendInt(buf, start.UnixNano(), 10)
		buf = append(buf, `","endTimeUnixNano":"`...)
		buf = strconv.AppendInt(buf, end.UnixNano(), 10)
		buf = append(buf, `","attributes":[`...)

		buf = appendKVStr(buf, false, "gen_ai.operation.name", "chat")
		buf = appendKVStr(buf, true, "gen_ai.system", genAISystem(ev.ClientProtocol))
		buf = appendKVStr(buf, true, "gen_ai.request.model", ev.RequestedModel)
		buf = appendKVStr(buf, true, "opengent.tenant.id", ev.TenantID)
		buf = appendKVStr(buf, true, "opengent.project.id", ev.ProjectID)
		buf = appendKVStr(buf, true, "opengent.caller.kind", ev.CallerKind)
		buf = appendKVInt(buf, true, "http.response.status_code", int64(ev.StatusCode))
		buf = appendKVInt(buf, true, "server.latency_ms", ev.LatencyMS)
		buf = appendKVBool(buf, true, "gen_ai.request.stream", ev.Stream)

		if ev.ServedModel != "" {
			buf = appendKVStr(buf, true, "gen_ai.response.model", ev.ServedModel)
		}
		if ev.RouteGroupID != "" {
			buf = appendKVStr(buf, true, "opengent.route_group.id", ev.RouteGroupID)
		}
		if ev.ProviderID != "" {
			buf = appendKVStr(buf, true, "opengent.provider.id", ev.ProviderID)
		}
		if ev.InputTokens > 0 {
			buf = appendKVInt(buf, true, "gen_ai.usage.input_tokens", ev.InputTokens)
		}
		if ev.OutputTokens > 0 {
			buf = appendKVInt(buf, true, "gen_ai.usage.output_tokens", ev.OutputTokens)
		}
		if ev.CacheReadTokens > 0 {
			buf = appendKVInt(buf, true, "gen_ai.usage.cache_read.input_tokens", ev.CacheReadTokens)
		}
		if ev.CacheWriteTokens > 0 {
			buf = appendKVInt(buf, true, "gen_ai.usage.cache_creation.input_tokens", ev.CacheWriteTokens)
		}
		if ev.ReasoningTokens > 0 {
			buf = appendKVInt(buf, true, "gen_ai.usage.reasoning_tokens", ev.ReasoningTokens)
		}
		if ev.HasFirstByte {
			buf = appendKVDouble(buf, true, "gen_ai.server.time_to_first_token", float64(ev.FirstByteMS)/1000.0)
		}
		if ev.StopReason != "" {
			buf = appendKVStr(buf, true, "gen_ai.response.finish_reason", ev.StopReason)
		}
		if ev.ErrorClass != "" {
			buf = appendKVStr(buf, true, "error.type", ev.ErrorClass)
		}
		if ev.CostAmount != "" {
			buf = appendKVStr(buf, true, "opengent.cost.amount", ev.CostAmount)
		}
		if ev.CostCurrency != "" {
			buf = appendKVStr(buf, true, "opengent.cost.currency", ev.CostCurrency)
		}
		if includeBodies {
			if ev.RequestBodyPreview != "" {
				buf = appendKVStr(buf, true, "gen_ai.prompt.preview", ev.RequestBodyPreview)
			}
			if ev.ResponseBodyPreview != "" {
				buf = appendKVStr(buf, true, "gen_ai.completion.preview", ev.ResponseBodyPreview)
			}
		}

		buf = append(buf, `],"status":{"code":`...)
		buf = strconv.AppendInt(buf, int64(statusCode), 10)
		buf = append(buf, `,"message":`...)
		buf = appendJSONString(buf, statusMsg)
		buf = append(buf, `}}`...)
	}

	buf = append(buf, `]}]}]`...)
	buf = append(buf, '}')
	return json.RawMessage(buf)
}

type metricBucketKey struct {
	system   string
	model    string
	tenantID string
	status   string
}

type metricBucket struct {
	key         metricBucketKey
	count       int64
	inputTok    int64
	outputTok   int64
	minStart    time.Time
	maxEnd      time.Time
	sumLatencyS float64
}

func BuildMetricsPayload(serviceName string, events []LLMSpanEvent) json.RawMessage {
	idxByKey := make(map[metricBucketKey]int, min(len(events), 64))
	buckets := make([]metricBucket, 0, min(len(events), 64))
	var now time.Time
	hasTokens := false

	for i := range events {
		ev := &events[i]
		end := ev.OccurredAt.UTC()
		if end.IsZero() {
			if now.IsZero() {
				now = time.Now().UTC()
			}
			end = now
		}
		dur := time.Duration(ev.LatencyMS) * time.Millisecond
		if dur < 0 {
			dur = 0
		}
		start := end.Add(-dur)
		k := metricBucketKey{
			system:   genAISystem(ev.ClientProtocol),
			model:    ev.RequestedModel,
			tenantID: ev.TenantID,
			status:   ev.Status,
		}
		idx, ok := idxByKey[k]
		if !ok {
			idx = len(buckets)
			idxByKey[k] = idx
			buckets = append(buckets, metricBucket{
				key:      k,
				minStart: start,
				maxEnd:   end,
			})
		}
		b := &buckets[idx]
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

	slices.SortFunc(buckets, func(a, b metricBucket) int {
		if c := strings.Compare(a.key.system, b.key.system); c != 0 {
			return c
		}
		if c := strings.Compare(a.key.model, b.key.model); c != 0 {
			return c
		}
		if c := strings.Compare(a.key.tenantID, b.key.tenantID); c != 0 {
			return c
		}
		return strings.Compare(a.key.status, b.key.status)
	})

	for i := range buckets {
		if buckets[i].inputTok > 0 || buckets[i].outputTok > 0 {
			hasTokens = true
			break
		}
	}

	buf := make([]byte, 0, 512+len(buckets)*640)
	buf = append(buf, `{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":`...)
	buf = appendJSONString(buf, serviceName)
	buf = append(buf, `}}]},"scopeMetrics":[{"scope":{"name":"opengent.model_gateway","version":"1.0.0"},"metrics":[{"name":"opengent.llm.requests","unit":"{request}","sum":{"aggregationTemporality":1,"isMonotonic":true,"dataPoints":[`...)

	for i := range buckets {
		b := &buckets[i]
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, `{"attributes":[`...)
		buf = appendMetricBaseAttrs(buf, b.key)
		buf = append(buf, `],"startTimeUnixNano":"`...)
		buf = strconv.AppendInt(buf, b.minStart.UnixNano(), 10)
		buf = append(buf, `","timeUnixNano":"`...)
		buf = strconv.AppendInt(buf, b.maxEnd.UnixNano(), 10)
		buf = append(buf, `","asInt":"`...)
		buf = strconv.AppendInt(buf, b.count, 10)
		buf = append(buf, `"}`...)
	}

	buf = append(buf, `]}},{"name":"gen_ai.client.operation.duration","unit":"s","gauge":{"dataPoints":[`...)
	for i := range buckets {
		b := &buckets[i]
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, `{"attributes":[`...)
		buf = appendMetricBaseAttrs(buf, b.key)
		buf = append(buf, `],"timeUnixNano":"`...)
		buf = strconv.AppendInt(buf, b.maxEnd.UnixNano(), 10)
		buf = append(buf, `","asDouble":`...)
		buf = appendJSONFloat(buf, b.sumLatencyS/float64(b.count))
		buf = append(buf, '}')
	}
	buf = append(buf, `]}}`...)

	if hasTokens {
		buf = append(buf, `,{"name":"gen_ai.client.token.usage","unit":"{token}","sum":{"aggregationTemporality":1,"isMonotonic":true,"dataPoints":[`...)
		firstTok := true
		for i := range buckets {
			b := &buckets[i]
			if b.inputTok > 0 {
				if !firstTok {
					buf = append(buf, ',')
				}
				firstTok = false
				buf = append(buf, `{"attributes":[`...)
				buf = appendMetricBaseAttrs(buf, b.key)
				buf = append(buf, `,{"key":"gen_ai.token.type","value":{"stringValue":"input"}}],"startTimeUnixNano":"`...)
				buf = strconv.AppendInt(buf, b.minStart.UnixNano(), 10)
				buf = append(buf, `","timeUnixNano":"`...)
				buf = strconv.AppendInt(buf, b.maxEnd.UnixNano(), 10)
				buf = append(buf, `","asInt":"`...)
				buf = strconv.AppendInt(buf, b.inputTok, 10)
				buf = append(buf, `"}`...)
			}
			if b.outputTok > 0 {
				if !firstTok {
					buf = append(buf, ',')
				}
				firstTok = false
				buf = append(buf, `{"attributes":[`...)
				buf = appendMetricBaseAttrs(buf, b.key)
				buf = append(buf, `,{"key":"gen_ai.token.type","value":{"stringValue":"output"}}],"startTimeUnixNano":"`...)
				buf = strconv.AppendInt(buf, b.minStart.UnixNano(), 10)
				buf = append(buf, `","timeUnixNano":"`...)
				buf = strconv.AppendInt(buf, b.maxEnd.UnixNano(), 10)
				buf = append(buf, `","asInt":"`...)
				buf = strconv.AppendInt(buf, b.outputTok, 10)
				buf = append(buf, `"}`...)
			}
		}
		buf = append(buf, `]}}`...)
	}

	buf = append(buf, `]}]}]}`...)
	return json.RawMessage(buf)
}

func appendMetricBaseAttrs(buf []byte, k metricBucketKey) []byte {
	buf = appendKVStr(buf, false, "gen_ai.system", k.system)
	buf = appendKVStr(buf, true, "gen_ai.request.model", k.model)
	buf = appendKVStr(buf, true, "opengent.tenant.id", k.tenantID)
	buf = appendKVStr(buf, true, "opengent.status", k.status)
	return buf
}

func fillDeterministicIDs(requestID string, traceID *[32]byte, spanID *[16]byte) {
	if strings.TrimSpace(requestID) == "" {
		var rnd [24]byte
		_, _ = rand.Read(rnd[:])
		hex.Encode(traceID[:], rnd[:16])
		hex.Encode(spanID[:], rnd[16:24])
		return
	}
	var sum [32]byte
	if len(requestID) <= 128 {
		var tmp [128]byte
		n := copy(tmp[:], requestID)
		sum = sha256.Sum256(tmp[:n])
	} else {
		sum = sha256.Sum256([]byte(requestID))
	}
	hex.Encode(traceID[:], sum[:16])
	hex.Encode(spanID[:], sum[16:24])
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

func appendKVStr(buf []byte, comma bool, k, v string) []byte {
	if comma {
		buf = append(buf, ',')
	}
	buf = append(buf, `{"key":"`...)
	buf = append(buf, k...)
	buf = append(buf, `","value":{"stringValue":`...)
	buf = appendJSONString(buf, v)
	buf = append(buf, `}}`...)
	return buf
}

func appendKVInt(buf []byte, comma bool, k string, v int64) []byte {
	if comma {
		buf = append(buf, ',')
	}
	buf = append(buf, `{"key":"`...)
	buf = append(buf, k...)
	buf = append(buf, `","value":{"intValue":"`...)
	buf = strconv.AppendInt(buf, v, 10)
	buf = append(buf, `"}}`...)
	return buf
}

func appendKVDouble(buf []byte, comma bool, k string, v float64) []byte {
	if comma {
		buf = append(buf, ',')
	}
	buf = append(buf, `{"key":"`...)
	buf = append(buf, k...)
	buf = append(buf, `","value":{"doubleValue":`...)
	buf = appendJSONFloat(buf, v)
	buf = append(buf, `}}`...)
	return buf
}

func appendKVBool(buf []byte, comma bool, k string, v bool) []byte {
	if comma {
		buf = append(buf, ',')
	}
	buf = append(buf, `{"key":"`...)
	buf = append(buf, k...)
	if v {
		buf = append(buf, `","value":{"boolValue":true}}`...)
	} else {
		buf = append(buf, `","value":{"boolValue":false}}`...)
	}
	return buf
}

func appendJSONFloat(buf []byte, v float64) []byte {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return append(buf, '0')
	}
	abs := math.Abs(v)
	format := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	buf = strconv.AppendFloat(buf, v, format, -1, 64)
	if format == 'e' {
		n := len(buf)
		if n >= 4 && buf[n-4] == 'e' && (buf[n-3] == '-' || buf[n-3] == '+') && buf[n-2] == '0' {
			buf[n-2] = buf[n-1]
			buf = buf[:n-1]
		}
	}
	return buf
}

const otlpHexDigits = "0123456789abcdef"

func appendJSONPrefixedString(buf []byte, prefix, s string) []byte {
	buf = append(buf, '"')
	buf = append(buf, prefix...)
	buf = appendJSONStringContent(buf, s)
	return append(buf, '"')
}

func appendJSONString(buf []byte, s string) []byte {
	buf = append(buf, '"')
	buf = appendJSONStringContent(buf, s)
	return append(buf, '"')
}

func appendJSONStringContent(buf []byte, s string) []byte {
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != '\\' && b != '"' && b != '<' && b != '>' && b != '&' {
				i++
				continue
			}
			if start < i {
				buf = append(buf, s[start:i]...)
			}
			switch b {
			case '\\', '"':
				buf = append(buf, '\\', b)
			case '\n':
				buf = append(buf, '\\', 'n')
			case '\r':
				buf = append(buf, '\\', 'r')
			case '\t':
				buf = append(buf, '\\', 't')
			default:
				buf = append(buf, '\\', 'u', '0', '0', otlpHexDigits[b>>4], otlpHexDigits[b&0x0f])
			}
			i++
			start = i
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		if c == utf8.RuneError && size == 1 {
			if start < i {
				buf = append(buf, s[start:i]...)
			}
			buf = append(buf, `\ufffd`...)
			i += size
			start = i
			continue
		}
		if c == '\u2028' || c == '\u2029' {
			if start < i {
				buf = append(buf, s[start:i]...)
			}
			buf = append(buf, `\u202`...)
			buf = append(buf, otlpHexDigits[c&0x0f])
			i += size
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		buf = append(buf, s[start:]...)
	}
	return buf
}
