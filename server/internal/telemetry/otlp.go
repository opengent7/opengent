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
	"maps"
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
	defaultQueueSize          = 2048
	defaultBatchSize          = 64
	defaultFlushInterval      = 5 * time.Second
	otlpHTTPTimeout           = 10 * time.Second
	otlpMaxRespBytes          = 16 << 10
	tenantCacheTTL            = 10 * time.Second
	otlpMaxPlatformWorkers    = 16
	otlpMaxWorkersPerTarget   = 8
	otlpMaxTargetWorkers      = 128
	otlpMaxTrackedTargets     = 512
	otlpTargetMaxQueuedEvents = 256
	otlpPlatformMaxEvents     = 4096
	otlpTenantRouterMaxEvents = 4096
	otlpFallbackLoadWorkers   = 8
	otlpBackoffThreshold      = 3
	otlpBackoffDuration       = 30 * time.Second
	otlpBackoffMaxEntries     = 1024
	otlpCacheMaxEntries       = 4096
	otlpCacheEpochMaxEntries  = 4096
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
	epoch     uint64
	expiresAt time.Time
}

type targetBackoffEntry struct {
	failures  int
	skipUntil time.Time
}

type targetBatch struct {
	target Target
	events []LLMSpanEvent
	epoch  uint64
}

type resolvedTenantTargets struct {
	targets []Target
	epoch   uint64
}

type targetQueue struct {
	key           string
	tenantID      string
	client        *http.Client
	batches       []targetBatch
	head          int
	queuedEvents  int
	servedBatches uint64
	activeWorkers int
	inPending     bool
}

func (q *targetQueue) enqueue(tgt Target, events []LLMSpanEvent, epoch uint64, maxEvents int) int {
	if len(events) == 0 {
		return 0
	}
	avail := maxEvents - q.queuedEvents
	if avail <= 0 {
		return len(events)
	}
	dropped := 0
	if len(events) > avail {
		dropped = len(events) - avail
		events = events[:avail:avail]
	} else {
		events = events[:len(events):len(events)]
	}
	q.batches = append(q.batches, targetBatch{target: tgt, events: events, epoch: epoch})
	q.queuedEvents += len(events)
	return dropped
}

func (q *targetQueue) prependBatch(tgt Target, events []LLMSpanEvent, epoch uint64) {
	if len(events) == 0 {
		return
	}
	b := targetBatch{target: tgt, events: events, epoch: epoch}
	if q.head > 0 {
		q.head--
		q.batches[q.head] = b
	} else {
		q.batches = append(q.batches, targetBatch{})
		copy(q.batches[1:], q.batches[:len(q.batches)-1])
		q.batches[0] = b
	}
	q.queuedEvents += len(events)
}

func (q *targetQueue) popBatch(maxBatch int) (Target, []LLMSpanEvent, uint64, bool) {
	if maxBatch < 1 {
		maxBatch = defaultBatchSize
	}
	for q.head < len(q.batches) && len(q.batches[q.head].events) == 0 {
		q.batches[q.head] = targetBatch{}
		q.head++
	}
	if q.head >= len(q.batches) {
		q.batches = q.batches[:0]
		q.head = 0
		return Target{}, nil, 0, false
	}

	first := &q.batches[q.head]
	if len(first.events) > maxBatch {
		out := first.events[:maxBatch:maxBatch]
		first.events = first.events[maxBatch:]
		q.queuedEvents -= maxBatch
		return first.target, out, first.epoch, true
	}

	tgt := first.target
	firstEvents := first.events
	batchEpoch := first.epoch
	q.batches[q.head] = targetBatch{}
	q.head++

	if len(firstEvents) == maxBatch || q.head >= len(q.batches) || q.batches[q.head].epoch != batchEpoch || !targetsEqual(tgt, q.batches[q.head].target) {
		q.queuedEvents -= len(firstEvents)
		q.compact()
		return tgt, firstEvents, batchEpoch, true
	}

	total := len(firstEvents)
	for i := q.head; i < len(q.batches) && total < maxBatch; i++ {
		if q.batches[i].epoch != batchEpoch || !targetsEqual(tgt, q.batches[i].target) {
			break
		}
		need := maxBatch - total
		if len(q.batches[i].events) <= need {
			total += len(q.batches[i].events)
		} else {
			total = maxBatch
		}
	}

	merged := make([]LLMSpanEvent, 0, total)
	merged = append(merged, firstEvents...)
	for q.head < len(q.batches) && len(merged) < maxBatch {
		next := &q.batches[q.head]
		if next.epoch != batchEpoch || !targetsEqual(tgt, next.target) {
			break
		}
		need := maxBatch - len(merged)
		if len(next.events) <= need {
			merged = append(merged, next.events...)
			q.batches[q.head] = targetBatch{}
			q.head++
		} else {
			merged = append(merged, next.events[:need]...)
			next.events = next.events[need:]
			break
		}
	}
	q.queuedEvents -= len(merged)
	q.compact()
	return tgt, merged, batchEpoch, true
}

func (q *targetQueue) dropOlderThanEpoch(minEpoch uint64) int {
	if q.head >= len(q.batches) {
		q.batches = q.batches[:0]
		q.head = 0
		return 0
	}
	dropped := 0
	dst := 0
	for i := q.head; i < len(q.batches); i++ {
		b := q.batches[i]
		if b.epoch < minEpoch {
			dropped += len(b.events)
			continue
		}
		q.batches[dst] = b
		dst++
	}
	clear(q.batches[dst:])
	q.batches = q.batches[:dst]
	q.head = 0
	q.queuedEvents -= dropped
	return dropped
}

func (q *targetQueue) clear() int {
	dropped := q.queuedEvents
	clear(q.batches)
	q.batches = q.batches[:0]
	q.head = 0
	q.queuedEvents = 0
	return dropped
}

func (q *targetQueue) compact() {
	if q.head >= len(q.batches) {
		q.batches = q.batches[:0]
		q.head = 0
		return
	}
	if q.head >= 32 && q.head*2 >= len(q.batches) {
		n := copy(q.batches, q.batches[q.head:])
		clear(q.batches[n:])
		q.batches = q.batches[:n]
		q.head = 0
	}
}

func targetsEqual(a, b Target) bool {
	if a.ID != b.ID ||
		a.Endpoint != b.Endpoint ||
		a.ServiceName != b.ServiceName ||
		a.ExportTraces != b.ExportTraces ||
		a.ExportMetrics != b.ExportMetrics ||
		a.IncludeBodies != b.IncludeBodies {
		return false
	}
	return maps.Equal(a.Headers, b.Headers)
}

func cloneTarget(t *Target) *Target {
	if t == nil {
		return nil
	}
	cp := *t
	if t.Headers != nil {
		cp.Headers = maps.Clone(t.Headers)
	}
	return &cp
}

type Exporter struct {
	platformTarget *Target
	tenantLoader   TenantTargetLoader
	batchSize      int
	flushInterval  time.Duration
	platformClient *http.Client
	tenantClient   *http.Client
	logger         *slog.Logger

	closeMu                  sync.RWMutex
	closed                   bool
	ch                       chan LLMSpanEvent
	done                     chan struct{}
	runCancel                context.CancelFunc
	dropped                  atomic.Int64
	platformDropped          atomic.Int64
	tenantRouterDropped      atomic.Int64
	tenantTargetDropped      atomic.Int64
	tenantInvalidatedDropped atomic.Int64

	workerWG sync.WaitGroup

	platformMu sync.Mutex
	platformQ  targetQueue

	routerMu           sync.Mutex
	routerBatches      [][]LLMSpanEvent
	routerHead         int
	routerQueuedEvents int
	routerClosed       bool
	routerWake         chan struct{}
	routerDone         chan struct{}

	targetsMu           sync.Mutex
	targets             map[string]*targetQueue
	pendingTargets      []*targetQueue
	pendingHead         int
	activeTenantWorkers int

	cacheMu        sync.RWMutex
	cache          map[string]cachedTenantTargets
	cacheEpoch     map[string]uint64
	cacheEpochBase uint64

	cancelsMu           sync.Mutex
	activeTenantCancels map[string]map[uint64]context.CancelFunc
	nextSendID          uint64

	beforeTenantSend func(tenantID string)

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
	runCtx, runCancel := context.WithCancel(context.Background())
	e := &Exporter{
		platformTarget: cloneTarget(opts.PlatformTarget),
		tenantLoader:   opts.TenantLoader,
		batchSize:      bs,
		flushInterval:  fi,
		platformClient: pc,
		tenantClient:   tc,
		logger:         opts.Logger,
		ch:             make(chan LLMSpanEvent, defaultQueueSize),
		done:           make(chan struct{}),
		runCancel:      runCancel,
		targets:        map[string]*targetQueue{},
		cache:          map[string]cachedTenantTargets{},
		cacheEpoch:     map[string]uint64{},
		backoff:        map[string]targetBackoffEntry{},
	}
	if e.tenantLoader != nil {
		e.routerWake = make(chan struct{}, 1)
		e.routerDone = make(chan struct{})
		go e.tenantRouterLoop(runCtx)
	}
	go e.loop(runCtx)
	return e
}

func (e *Exporter) tenantEpochLocked(tenantID string) uint64 {
	if v, ok := e.cacheEpoch[tenantID]; ok && v > e.cacheEpochBase {
		return v
	}
	return e.cacheEpochBase
}

func (e *Exporter) tenantEpoch(tenantID string) uint64 {
	e.cacheMu.RLock()
	epoch := e.tenantEpochLocked(tenantID)
	e.cacheMu.RUnlock()
	return epoch
}

func (e *Exporter) tenantEpochMatches(tenantID string, epoch uint64) bool {
	return e.tenantEpoch(tenantID) == epoch
}

func (e *Exporter) InvalidateTenant(tenantID string) {
	if e == nil || tenantID == "" {
		return
	}
	var toCancel []context.CancelFunc

	e.cacheMu.Lock()
	delete(e.cache, tenantID)
	if e.cacheEpoch == nil {
		e.cacheEpoch = map[string]uint64{}
	}
	next := e.tenantEpochLocked(tenantID) + 1
	if len(e.cacheEpoch) >= otlpCacheEpochMaxEntries {
		maxEpoch := e.cacheEpochBase
		for _, v := range e.cacheEpoch {
			if v > maxEpoch {
				maxEpoch = v
			}
		}
		if next > maxEpoch {
			maxEpoch = next
		}
		e.cacheEpochBase = maxEpoch + 1
		clear(e.cacheEpoch)
		clear(e.cache)
		e.cancelsMu.Lock()
		for _, m := range e.activeTenantCancels {
			for _, cancel := range m {
				toCancel = append(toCancel, cancel)
			}
		}
		clear(e.activeTenantCancels)
		e.cancelsMu.Unlock()
	} else {
		e.cacheEpoch[tenantID] = next
		e.cancelsMu.Lock()
		if m := e.activeTenantCancels[tenantID]; len(m) > 0 {
			for _, cancel := range m {
				toCancel = append(toCancel, cancel)
			}
			delete(e.activeTenantCancels, tenantID)
		}
		e.cancelsMu.Unlock()
	}
	e.cacheMu.Unlock()

	for _, cancel := range toCancel {
		cancel()
	}
}

func (e *Exporter) beginTenantSend(parentCtx context.Context, tenantID string, batchEpoch uint64) (context.Context, func(), uint64, bool) {
	e.cacheMu.RLock()
	curEpoch := e.tenantEpochLocked(tenantID)
	if curEpoch != batchEpoch {
		e.cacheMu.RUnlock()
		return nil, nil, curEpoch, false
	}
	sendCtx, cancel := context.WithTimeout(parentCtx, otlpHTTPTimeout)
	e.cancelsMu.Lock()
	e.nextSendID++
	sendID := e.nextSendID
	if e.activeTenantCancels == nil {
		e.activeTenantCancels = map[string]map[uint64]context.CancelFunc{}
	}
	m := e.activeTenantCancels[tenantID]
	if m == nil {
		m = map[uint64]context.CancelFunc{}
		e.activeTenantCancels[tenantID] = m
	}
	m[sendID] = cancel
	e.cancelsMu.Unlock()
	e.cacheMu.RUnlock()

	finish := func() {
		e.cancelsMu.Lock()
		if active := e.activeTenantCancels[tenantID]; active != nil {
			delete(active, sendID)
			if len(active) == 0 {
				delete(e.activeTenantCancels, tenantID)
			}
		}
		e.cancelsMu.Unlock()
		cancel()
	}
	return sendCtx, finish, curEpoch, true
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
	if !e.closed {
		e.closed = true
		if e.ch != nil {
			close(e.ch)
		}
	}
	e.closeMu.Unlock()

	if e.done == nil {
		return nil
	}
	select {
	case <-e.done:
		return nil
	default:
	}
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		if e.runCancel != nil {
			e.runCancel()
		}
		return ctx.Err()
	}
}

func (e *Exporter) effectiveBatchSize() int {
	if e.batchSize < 1 {
		return defaultBatchSize
	}
	return e.batchSize
}

func (e *Exporter) targetMaxEvents() int {
	return max(otlpTargetMaxQueuedEvents, e.effectiveBatchSize()*4)
}

func (e *Exporter) platformMaxEvents() int {
	return max(otlpPlatformMaxEvents, e.effectiveBatchSize()*4)
}

func (e *Exporter) routerMaxEvents() int {
	return max(otlpTenantRouterMaxEvents, e.effectiveBatchSize()*4)
}

func (e *Exporter) recordPlatformDrop(count int) {
	if count <= 0 {
		return
	}
	next := e.platformDropped.Add(int64(count))
	prev := next - int64(count)
	if e.logger != nil && (prev == 0 || prev/500 < next/500) {
		e.logger.Warn("otlp platform queue saturated; dropping metadata events", "dropped_total", next)
	}
}

func (e *Exporter) recordTenantRouterDrop(count int) {
	if count <= 0 {
		return
	}
	next := e.tenantRouterDropped.Add(int64(count))
	prev := next - int64(count)
	if e.logger != nil && (prev == 0 || prev/500 < next/500) {
		e.logger.Warn("otlp tenant router queue saturated; dropping metadata events", "dropped_total", next)
	}
}

func (e *Exporter) recordTenantTargetDrop(tenantID string, count int) {
	if count <= 0 {
		return
	}
	next := e.tenantTargetDropped.Add(int64(count))
	prev := next - int64(count)
	if e.logger != nil && (prev == 0 || prev/500 < next/500) {
		e.logger.Warn("otlp tenant target queue saturated; dropping metadata events", "tenant_id", tenantID, "dropped_total", next)
	}
}

func (e *Exporter) recordTenantInvalidatedDrop(tenantID string, count int) {
	if count <= 0 {
		return
	}
	next := e.tenantInvalidatedDropped.Add(int64(count))
	prev := next - int64(count)
	if e.logger != nil && (prev == 0 || prev/500 < next/500) {
		e.logger.Warn("otlp tenant target invalidated; dropping stale queued metadata events", "tenant_id", tenantID, "dropped_total", next)
	}
}

func classifyLoaderError(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	default:
		return "loader_error"
	}
}

func (e *Exporter) loop(ctx context.Context) {
	defer func() {
		if e.runCancel != nil {
			e.runCancel()
		}
		close(e.done)
	}()
	ticker := time.NewTicker(e.flushInterval)
	defer ticker.Stop()

	bs := e.effectiveBatchSize()
	batch := make([]LLMSpanEvent, 0, bs)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		cp := make([]LLMSpanEvent, len(batch))
		copy(cp, batch)
		batch = batch[:0]
		e.dispatchBatchAsync(ctx, cp)
	}
	shutdown := func() {
		if e.routerDone != nil {
			e.closeTenantRouter()
			<-e.routerDone
		}
		e.workerWG.Wait()
	}

	for {
		select {
		case <-ctx.Done():
			shutdown()
			return
		case ev, ok := <-e.ch:
			if !ok {
				if ctx.Err() == nil {
					flush()
				}
				shutdown()
				return
			}
			if ctx.Err() != nil {
				shutdown()
				return
			}
			batch = append(batch, ev)
		drainBuffered:
			for len(batch) < bs {
				select {
				case nextEv, nextOK := <-e.ch:
					if !nextOK {
						if ctx.Err() == nil {
							flush()
						}
						shutdown()
						return
					}
					batch = append(batch, nextEv)
				default:
					break drainBuffered
				}
			}
			if len(batch) >= bs {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func (e *Exporter) dispatchBatchAsync(ctx context.Context, events []LLMSpanEvent) {
	if len(events) == 0 || ctx.Err() != nil {
		return
	}
	if e.platformTarget != nil {
		e.enqueuePlatform(ctx, events)
	}
	if e.tenantLoader != nil {
		e.enqueueTenantRouter(ctx, events)
	}
}

func (e *Exporter) enqueuePlatform(ctx context.Context, events []LLMSpanEvent) {
	if e.platformTarget == nil || len(events) == 0 || ctx.Err() != nil {
		return
	}
	bs := e.effectiveBatchSize()
	e.platformMu.Lock()
	if ctx.Err() != nil {
		e.platformMu.Unlock()
		return
	}
	dropped := e.platformQ.enqueue(*e.platformTarget, events, 0, e.platformMaxEvents())
	for e.platformQ.queuedEvents > 0 && e.platformQ.activeWorkers < otlpMaxPlatformWorkers {
		tgt, batchEvents, _, ok := e.platformQ.popBatch(bs)
		if !ok {
			break
		}
		e.platformQ.activeWorkers++
		e.workerWG.Add(1)
		go e.runPlatformWorker(ctx, tgt, batchEvents)
	}
	e.platformMu.Unlock()
	if dropped > 0 {
		e.recordPlatformDrop(dropped)
	}
}

func (e *Exporter) runPlatformWorker(ctx context.Context, tgt Target, events []LLMSpanEvent) {
	defer e.workerWG.Done()
	bs := e.effectiveBatchSize()
	for {
		if ctx.Err() != nil {
			e.platformMu.Lock()
			e.platformQ.clear()
			e.platformQ.activeWorkers--
			e.platformMu.Unlock()
			return
		}
		tctx, cancel := context.WithTimeout(ctx, otlpHTTPTimeout)
		e.sendToTarget(tctx, e.platformClient, tgt, events)
		cancel()

		e.platformMu.Lock()
		if ctx.Err() != nil {
			e.platformQ.clear()
			e.platformQ.activeWorkers--
			e.platformMu.Unlock()
			return
		}
		nextTgt, nextEvents, _, ok := e.platformQ.popBatch(bs)
		if !ok {
			e.platformQ.activeWorkers--
			e.platformMu.Unlock()
			return
		}
		e.platformMu.Unlock()
		tgt, events = nextTgt, nextEvents
	}
}

func (e *Exporter) enqueueTenantRouter(ctx context.Context, events []LLMSpanEvent) {
	hasTenant := false
	for i := range events {
		if events[i].TenantID != "" {
			hasTenant = true
			break
		}
	}
	if !hasTenant {
		return
	}

	maxEvents := e.routerMaxEvents()
	e.routerMu.Lock()
	if e.routerClosed || ctx.Err() != nil {
		e.routerMu.Unlock()
		return
	}
	avail := maxEvents - e.routerQueuedEvents
	if avail <= 0 {
		e.routerMu.Unlock()
		e.recordTenantRouterDrop(len(events))
		return
	}
	dropped := 0
	if len(events) > avail {
		dropped = len(events) - avail
		events = events[:avail:avail]
	} else {
		events = events[:len(events):len(events)]
	}
	e.routerBatches = append(e.routerBatches, events)
	e.routerQueuedEvents += len(events)
	e.routerMu.Unlock()

	select {
	case e.routerWake <- struct{}{}:
	default:
	}
	if dropped > 0 {
		e.recordTenantRouterDrop(dropped)
	}
}

func (e *Exporter) closeTenantRouter() {
	e.routerMu.Lock()
	e.routerClosed = true
	e.routerMu.Unlock()
	select {
	case e.routerWake <- struct{}{}:
	default:
	}
}

func (e *Exporter) tenantRouterLoop(ctx context.Context) {
	defer close(e.routerDone)
	drainLimit := e.targetMaxEvents()

	for {
		if ctx.Err() != nil {
			e.routerMu.Lock()
			clear(e.routerBatches)
			e.routerBatches = e.routerBatches[:0]
			e.routerHead = 0
			e.routerQueuedEvents = 0
			e.routerMu.Unlock()
			return
		}

		e.routerMu.Lock()
		if e.routerHead >= len(e.routerBatches) {
			e.routerBatches = e.routerBatches[:0]
			e.routerHead = 0
			if e.routerClosed {
				e.routerMu.Unlock()
				return
			}
			e.routerMu.Unlock()
			select {
			case <-e.routerWake:
			case <-ctx.Done():
			}
			continue
		}

		first := e.routerBatches[e.routerHead]
		e.routerBatches[e.routerHead] = nil
		e.routerHead++
		var batch []LLMSpanEvent
		if e.routerHead >= len(e.routerBatches) || len(first) >= drainLimit {
			batch = first
			e.routerQueuedEvents -= len(first)
		} else {
			total := len(first)
			end := e.routerHead
			for end < len(e.routerBatches) && total+len(e.routerBatches[end]) <= drainLimit {
				total += len(e.routerBatches[end])
				end++
			}
			if end == e.routerHead {
				batch = first
				e.routerQueuedEvents -= len(first)
			} else {
				batch = make([]LLMSpanEvent, 0, total)
				batch = append(batch, first...)
				for e.routerHead < end {
					batch = append(batch, e.routerBatches[e.routerHead]...)
					e.routerBatches[e.routerHead] = nil
					e.routerHead++
				}
				e.routerQueuedEvents -= len(batch)
			}
		}
		if e.routerHead >= len(e.routerBatches) {
			e.routerBatches = e.routerBatches[:0]
			e.routerHead = 0
		} else if e.routerHead >= 32 && e.routerHead*2 >= len(e.routerBatches) {
			n := copy(e.routerBatches, e.routerBatches[e.routerHead:])
			clear(e.routerBatches[n:])
			e.routerBatches = e.routerBatches[:n]
			e.routerHead = 0
		}
		e.routerMu.Unlock()

		e.routeTenantEvents(ctx, batch)
	}
}

func (e *Exporter) shouldSkipTarget(key string, now time.Time) bool {
	e.backoffMu.Lock()
	defer e.backoffMu.Unlock()
	st, ok := e.backoff[key]
	return ok && now.Before(st.skipUntil)
}

func (e *Exporter) targetConcurrencyCap(key string, now time.Time) (int, bool) {
	e.backoffMu.Lock()
	st, ok := e.backoff[key]
	e.backoffMu.Unlock()
	if ok {
		if now.Before(st.skipUntil) {
			return 0, true
		}
		if st.failures > 0 {
			return 1, false
		}
	}
	return otlpMaxWorkersPerTarget, false
}

func (e *Exporter) recordTargetResult(key string, ok bool, now time.Time) (int, bool) {
	e.backoffMu.Lock()
	defer e.backoffMu.Unlock()
	if ok {
		delete(e.backoff, key)
		return otlpMaxWorkersPerTarget, false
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
		e.backoff[key] = st
		return 0, true
	}
	e.backoff[key] = st
	return 1, false
}

func (e *Exporter) flushBatch(events []LLMSpanEvent) {
	if len(events) == 0 {
		return
	}
	ctx := context.Background()
	if e.platformTarget != nil {
		e.enqueuePlatform(ctx, events)
	}
	if e.tenantLoader != nil {
		e.routeTenantEvents(ctx, events)
	}
	e.workerWG.Wait()
}

func (e *Exporter) routeTenantEvents(ctx context.Context, events []LLMSpanEvent) {
	if e.tenantLoader == nil || len(events) == 0 || ctx.Err() != nil {
		return
	}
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
	if len(tenantOrder) == 0 {
		return
	}

	loadCtx, loadCancel := context.WithTimeout(ctx, otlpHTTPTimeout)
	targetsByTenant := e.resolveTenantTargets(loadCtx, tenantOrder)
	loadCancel()
	if ctx.Err() != nil {
		return
	}

	now := time.Now()
	for _, tenantID := range tenantOrder {
		res := targetsByTenant[tenantID]
		if len(res.targets) == 0 {
			continue
		}
		tEvents := byTenant[tenantID]
		tEvents = tEvents[:len(tEvents):len(tEvents)]
		if !e.tenantEpochMatches(tenantID, res.epoch) {
			e.recordTenantInvalidatedDrop(tenantID, len(tEvents)*len(res.targets))
			continue
		}
		for _, tgt := range res.targets {
			tgtKey := tgt.ID
			if tgtKey == "" {
				tgtKey = tgt.Endpoint
			}
			key := "tenant:" + tenantID + ":" + tgtKey
			if e.shouldSkipTarget(key, now) {
				continue
			}
			e.enqueueTenantTarget(ctx, key, tenantID, tgt, tEvents, res.epoch)
		}
	}
}

func (e *Exporter) enqueueTenantTarget(ctx context.Context, key, tenantID string, tgt Target, events []LLMSpanEvent, epoch uint64) {
	if len(events) == 0 || ctx.Err() != nil {
		return
	}
	bs := e.effectiveBatchSize()
	maxEvents := e.targetMaxEvents()
	var (
		evictedTenantID string
		evictedDropped  int
	)

	e.targetsMu.Lock()
	if ctx.Err() != nil {
		e.targetsMu.Unlock()
		return
	}
	maxPerTarget, skip := e.targetConcurrencyCap(key, time.Now())
	if skip {
		if q := e.targets[key]; q != nil {
			q.clear()
			if q.activeWorkers == 0 && !q.inPending {
				delete(e.targets, key)
			}
		}
		e.targetsMu.Unlock()
		return
	}
	if e.targets == nil {
		e.targets = map[string]*targetQueue{}
	}
	q := e.targets[key]
	if q == nil {
		if len(e.targets) >= otlpMaxTrackedTargets {
			var evicted bool
			evictedTenantID, evictedDropped, evicted = e.evictPendingVictimLocked(maxEvents)
			if !evicted {
				e.targetsMu.Unlock()
				e.recordTenantTargetDrop(tenantID, len(events))
				return
			}
		}
		q = &targetQueue{
			key:      key,
			tenantID: tenantID,
			client:   e.tenantClient,
		}
		e.targets[key] = q
	}
	dropped := q.enqueue(tgt, events, epoch, maxEvents)
	for q.queuedEvents > 0 && q.activeWorkers < maxPerTarget && e.activeTenantWorkers < otlpMaxTargetWorkers {
		popTgt, popEvents, popEpoch, ok := q.popBatch(bs)
		if !ok {
			break
		}
		if q.inPending {
			q.inPending = false
		}
		q.activeWorkers++
		e.activeTenantWorkers++
		e.workerWG.Add(1)
		go e.runTenantWorker(ctx, q, popTgt, popEvents, popEpoch)
	}
	if q.queuedEvents == 0 && q.activeWorkers == 0 && !q.inPending {
		delete(e.targets, key)
	} else if q.queuedEvents > 0 && q.activeWorkers == 0 && !q.inPending {
		q.inPending = true
		e.pendingTargets = append(e.pendingTargets, q)
	}
	e.targetsMu.Unlock()

	if evictedDropped > 0 {
		e.recordTenantTargetDrop(evictedTenantID, evictedDropped)
	}
	if dropped > 0 {
		e.recordTenantTargetDrop(tenantID, dropped)
	}
}

func (e *Exporter) runTenantWorker(ctx context.Context, q *targetQueue, initTgt Target, initEvents []LLMSpanEvent, initEpoch uint64) {
	defer e.workerWG.Done()
	hasInit := len(initEvents) > 0
	for q != nil {
		q = e.drainTenantTargetAndNext(ctx, q, initTgt, initEvents, initEpoch, hasInit)
		hasInit = false
		initTgt = Target{}
		initEvents = nil
		initEpoch = 0
	}
}

func (e *Exporter) drainTenantTargetAndNext(
	ctx context.Context,
	q *targetQueue,
	initTgt Target,
	initEvents []LLMSpanEvent,
	initEpoch uint64,
	hasInit bool,
) *targetQueue {
	bs := e.effectiveBatchSize()

	for {
		e.targetsMu.Lock()
		if ctx.Err() != nil {
			q.clear()
			q.activeWorkers--
			if q.activeWorkers == 0 && q.queuedEvents == 0 && !q.inPending {
				delete(e.targets, q.key)
			}
			e.activeTenantWorkers--
			e.clearPendingLocked()
			e.targetsMu.Unlock()
			return nil
		}
		maxPerTarget, skip := e.targetConcurrencyCap(q.key, time.Now())
		if skip {
			q.clear()
			q.activeWorkers--
			if q.activeWorkers == 0 && q.queuedEvents == 0 && !q.inPending {
				delete(e.targets, q.key)
			}
			next := e.popPendingLocked()
			if next == nil {
				e.activeTenantWorkers--
			}
			e.targetsMu.Unlock()
			return next
		}
		if q.activeWorkers > maxPerTarget {
			if hasInit {
				q.prependBatch(initTgt, initEvents, initEpoch)
			}
			q.activeWorkers--
			if q.activeWorkers == 0 && q.queuedEvents == 0 && !q.inPending {
				delete(e.targets, q.key)
			}
			next := e.popPendingLocked()
			if next == nil {
				e.activeTenantWorkers--
			}
			e.targetsMu.Unlock()
			return next
		}

		var (
			tgt        Target
			events     []LLMSpanEvent
			batchEpoch uint64
		)
		if hasInit {
			tgt, events, batchEpoch = initTgt, initEvents, initEpoch
			hasInit = false
			initTgt = Target{}
			initEvents = nil
			initEpoch = 0
		} else {
			var ok bool
			tgt, events, batchEpoch, ok = q.popBatch(bs)
			if !ok {
				q.activeWorkers--
				if q.activeWorkers == 0 && q.queuedEvents == 0 && !q.inPending {
					delete(e.targets, q.key)
				}
				next := e.popPendingLocked()
				if next == nil {
					e.activeTenantWorkers--
				}
				e.targetsMu.Unlock()
				return next
			}
		}
		e.targetsMu.Unlock()

		sendCtx, finish, curEpoch, okEpoch := e.beginTenantSend(ctx, q.tenantID, batchEpoch)
		if !okEpoch {
			next, yield := e.dropInvalidatedTenantBatch(q, curEpoch, len(events))
			if yield {
				return next
			}
			continue
		}

		okSend := e.execTenantSend(sendCtx, finish, q, tgt, events)
		if postEpoch := e.tenantEpoch(q.tenantID); postEpoch != batchEpoch {
			dropped := 0
			if !okSend {
				dropped = len(events)
			}
			next, yield := e.dropInvalidatedTenantBatch(q, postEpoch, dropped)
			if yield {
				return next
			}
			continue
		}

		e.targetsMu.Lock()
		q.servedBatches++
		if ctx.Err() != nil {
			q.clear()
			q.activeWorkers--
			if q.activeWorkers == 0 && q.queuedEvents == 0 && !q.inPending {
				delete(e.targets, q.key)
			}
			e.activeTenantWorkers--
			e.clearPendingLocked()
			e.targetsMu.Unlock()
			return nil
		}
		postMax, postSkip := e.recordTargetResult(q.key, okSend, time.Now())
		if postSkip {
			q.clear()
			q.activeWorkers--
			if q.activeWorkers == 0 && q.queuedEvents == 0 && !q.inPending {
				delete(e.targets, q.key)
			}
			next := e.popPendingLocked()
			if next == nil {
				e.activeTenantWorkers--
			}
			e.targetsMu.Unlock()
			return next
		}
		if q.queuedEvents == 0 {
			q.activeWorkers--
			if q.activeWorkers == 0 && !q.inPending {
				delete(e.targets, q.key)
			}
			next := e.popPendingLocked()
			if next == nil {
				e.activeTenantWorkers--
			}
			e.targetsMu.Unlock()
			return next
		}
		if q.activeWorkers > postMax {
			q.activeWorkers--
			next := e.popPendingLocked()
			if next == nil {
				e.activeTenantWorkers--
			}
			e.targetsMu.Unlock()
			return next
		}
		if next := e.popPendingLocked(); next != nil {
			q.activeWorkers--
			if q.activeWorkers == 0 && !q.inPending {
				q.inPending = true
				e.pendingTargets = append(e.pendingTargets, q)
			}
			e.targetsMu.Unlock()
			return next
		}
		for q.queuedEvents > bs && q.activeWorkers < postMax && e.activeTenantWorkers < otlpMaxTargetWorkers {
			popTgt, popEvents, popEpoch, ok := q.popBatch(bs)
			if !ok {
				break
			}
			q.activeWorkers++
			e.activeTenantWorkers++
			e.workerWG.Add(1)
			go e.runTenantWorker(ctx, q, popTgt, popEvents, popEpoch)
		}
		e.targetsMu.Unlock()
	}
}

func (e *Exporter) execTenantSend(sendCtx context.Context, finish func(), q *targetQueue, tgt Target, events []LLMSpanEvent) bool {
	defer finish()
	if e.beforeTenantSend != nil {
		e.beforeTenantSend(q.tenantID)
	}
	return e.sendToTarget(sendCtx, q.client, tgt, events)
}

func (e *Exporter) dropInvalidatedTenantBatch(q *targetQueue, curEpoch uint64, baseDropped int) (*targetQueue, bool) {
	e.targetsMu.Lock()
	dropped := baseDropped + q.dropOlderThanEpoch(curEpoch)
	var (
		next  *targetQueue
		yield bool
	)
	if q.queuedEvents == 0 {
		q.activeWorkers--
		if q.activeWorkers == 0 && !q.inPending {
			delete(e.targets, q.key)
		}
		next = e.popPendingLocked()
		if next == nil {
			e.activeTenantWorkers--
		}
		yield = true
	} else if next = e.popPendingLocked(); next != nil {
		q.activeWorkers--
		if q.activeWorkers == 0 && !q.inPending {
			q.inPending = true
			e.pendingTargets = append(e.pendingTargets, q)
		}
		yield = true
	}
	e.targetsMu.Unlock()
	if dropped > 0 {
		e.recordTenantInvalidatedDrop(q.tenantID, dropped)
	}
	return next, yield
}

func (e *Exporter) evictPendingVictimLocked(maxEvents int) (tenantID string, dropped int, evicted bool) {
	for i := e.pendingHead; i < len(e.pendingTargets); i++ {
		cand := e.pendingTargets[i]
		if cand == nil || cand.activeWorkers > 0 || !cand.inPending {
			continue
		}
		if cand.servedBatches > 0 || cand.queuedEvents >= maxEvents {
			e.pendingTargets[i] = nil
			cand.inPending = false
			dropped = cand.clear()
			tenantID = cand.tenantID
			delete(e.targets, cand.key)
			e.compactPendingLocked()
			return tenantID, dropped, true
		}
	}
	return "", 0, false
}

func (e *Exporter) compactPendingLocked() {
	if e.pendingHead >= len(e.pendingTargets) {
		e.pendingTargets = e.pendingTargets[:0]
		e.pendingHead = 0
		return
	}
	if len(e.pendingTargets) < otlpMaxTrackedTargets*2 && (e.pendingHead < 64 || e.pendingHead*2 < len(e.pendingTargets)) {
		return
	}
	dst := 0
	for i := e.pendingHead; i < len(e.pendingTargets); i++ {
		if e.pendingTargets[i] != nil {
			e.pendingTargets[dst] = e.pendingTargets[i]
			dst++
		}
	}
	clear(e.pendingTargets[dst:])
	e.pendingTargets = e.pendingTargets[:dst]
	e.pendingHead = 0
}

func (e *Exporter) popPendingLocked() *targetQueue {
	for e.pendingHead < len(e.pendingTargets) {
		next := e.pendingTargets[e.pendingHead]
		e.pendingTargets[e.pendingHead] = nil
		e.pendingHead++
		e.compactPendingLocked()
		if next == nil || !next.inPending {
			continue
		}
		next.inPending = false
		if next.queuedEvents == 0 {
			if next.activeWorkers == 0 {
				delete(e.targets, next.key)
			}
			continue
		}
		next.activeWorkers++
		return next
	}
	return nil
}

func (e *Exporter) clearPendingLocked() {
	for i := e.pendingHead; i < len(e.pendingTargets); i++ {
		pq := e.pendingTargets[i]
		e.pendingTargets[i] = nil
		if pq == nil || !pq.inPending {
			continue
		}
		pq.clear()
		pq.inPending = false
		if pq.activeWorkers == 0 {
			delete(e.targets, pq.key)
		}
	}
	e.pendingTargets = e.pendingTargets[:0]
	e.pendingHead = 0
}

func (e *Exporter) evictCacheIfFullLocked(now time.Time) {
	if len(e.cache) < otlpCacheMaxEntries {
		return
	}
	for k, v := range e.cache {
		if !now.Before(v.expiresAt) {
			delete(e.cache, k)
		}
	}
	if len(e.cache) >= otlpCacheMaxEntries {
		clear(e.cache)
	}
}

func (e *Exporter) resolveTenantTargets(ctx context.Context, tenantIDs []string) map[string]resolvedTenantTargets {
	resolved := make(map[string]resolvedTenantTargets, len(tenantIDs))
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
		epoch := e.tenantEpochLocked(tenantID)
		if entry, ok := e.cache[tenantID]; ok && entry.epoch == epoch && now.Before(entry.expiresAt) {
			resolved[tenantID] = resolvedTenantTargets{targets: entry.targets, epoch: epoch}
			continue
		}
		if missedEpoch == nil {
			missedEpoch = make(map[string]uint64, len(tenantIDs))
		}
		if _, queued := missedEpoch[tenantID]; queued {
			continue
		}
		missed = append(missed, tenantID)
		missedEpoch[tenantID] = epoch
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
				epoch := missedEpoch[tenantID]
				resolved[tenantID] = resolvedTenantTargets{targets: targets, epoch: epoch}
				if e.tenantEpochLocked(tenantID) == epoch {
					if _, exists := e.cache[tenantID]; !exists {
						e.evictCacheIfFullLocked(now)
					}
					e.cache[tenantID] = cachedTenantTargets{targets: targets, epoch: epoch, expiresAt: expiresAt}
				}
			}
			e.cacheMu.Unlock()
			return resolved
		}
		if e.logger != nil && ctx.Err() == nil {
			e.logger.WarnContext(ctx, "batch load tenant otlp exporters failed; falling back to per-tenant load", "tenant_count", len(missed), "error_class", classifyLoaderError(err))
		}
	}

	if ctx.Err() != nil {
		return resolved
	}
	if len(missed) == 1 {
		targets, epoch := e.loadTenantTargets(ctx, missed[0])
		resolved[missed[0]] = resolvedTenantTargets{targets: targets, epoch: epoch}
		return resolved
	}

	results := make([]resolvedTenantTargets, len(missed))
	workers := min(len(missed), otlpFallbackLoadWorkers)
	var nextIdx atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				i := int(nextIdx.Add(1) - 1)
				if i >= len(missed) {
					return
				}
				targets, epoch := e.loadTenantTargets(ctx, missed[i])
				results[i] = resolvedTenantTargets{targets: targets, epoch: epoch}
			}
		}()
	}
	wg.Wait()
	for i, tenantID := range missed {
		resolved[tenantID] = results[i]
	}
	return resolved
}

func (e *Exporter) loadTenantTargets(ctx context.Context, tenantID string) ([]Target, uint64) {
	now := time.Now()
	e.cacheMu.RLock()
	entry, ok := e.cache[tenantID]
	epoch := e.tenantEpochLocked(tenantID)
	e.cacheMu.RUnlock()
	if ok && entry.epoch == epoch && now.Before(entry.expiresAt) {
		return entry.targets, epoch
	}
	targets, err := e.tenantLoader.LoadTenantOTLPTargets(ctx, tenantID)
	if err != nil {
		if e.logger != nil && ctx.Err() == nil {
			e.logger.WarnContext(ctx, "load tenant otlp exporters failed", "tenant_id", tenantID, "error_class", classifyLoaderError(err))
		}
		return nil, epoch
	}
	e.cacheMu.Lock()
	if e.cache == nil {
		e.cache = map[string]cachedTenantTargets{}
	}
	if e.tenantEpochLocked(tenantID) == epoch {
		if _, exists := e.cache[tenantID]; !exists {
			e.evictCacheIfFullLocked(now)
		}
		e.cache[tenantID] = cachedTenantTargets{targets: targets, epoch: epoch, expiresAt: now.Add(tenantCacheTTL)}
	}
	e.cacheMu.Unlock()
	return targets, epoch
}

func (e *Exporter) sendToTarget(ctx context.Context, client *http.Client, tgt Target, events []LLMSpanEvent) bool {
	if ctx.Err() != nil {
		return false
	}
	base := strings.TrimRight(tgt.Endpoint, "/")
	if base == "" {
		return true
	}
	serviceName := tgt.ServiceName
	if serviceName == "" {
		serviceName = "opengent-gateway"
	}
	sendTraces := func() bool {
		if ctx.Err() != nil {
			return false
		}
		payload := BuildTracesPayload(serviceName, events, tgt.IncludeBodies)
		if _, errClass, err := postOTLPJSON(ctx, client, base+"/v1/traces", tgt.Headers, payload); err != nil {
			if e.logger != nil && !errors.Is(ctx.Err(), context.Canceled) {
				e.logger.WarnContext(ctx, "otlp trace export failed", "error_class", errClass)
			}
			return false
		}
		return true
	}
	sendMetrics := func() bool {
		if ctx.Err() != nil {
			return false
		}
		payload := BuildMetricsPayload(serviceName, events)
		if _, errClass, err := postOTLPJSON(ctx, client, base+"/v1/metrics", tgt.Headers, payload); err != nil {
			if e.logger != nil && !errors.Is(ctx.Err(), context.Canceled) {
				e.logger.WarnContext(ctx, "otlp metric export failed", "error_class", errClass)
			}
			return false
		}
		return true
	}

	switch {
	case tgt.ExportTraces && tgt.ExportMetrics:
		var (
			wg       sync.WaitGroup
			metricOK bool
		)
		wg.Add(1)
		go func() {
			defer wg.Done()
			metricOK = sendMetrics()
		}()
		traceOK := sendTraces()
		wg.Wait()
		return traceOK && metricOK
	case tgt.ExportTraces:
		return sendTraces()
	case tgt.ExportMetrics:
		return sendMetrics()
	default:
		return true
	}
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

func postOTLPJSON(ctx context.Context, client *http.Client, targetURL string, headers map[string]string, raw json.RawMessage) (int, string, error) {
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
