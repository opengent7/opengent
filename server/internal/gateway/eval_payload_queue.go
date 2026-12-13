package gateway

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

const (
	// DefaultEvalPayloadQueueCapacity bounds buffered Eval trial payloads awaiting DB encryption/persistence.
	DefaultEvalPayloadQueueCapacity = 256
	// DefaultEvalPayloadQueueMaxBytes caps total in-memory scrubbed body bytes held in the queue (16 MiB).
	DefaultEvalPayloadQueueMaxBytes int64 = 16 << 20
	// DefaultEvalPayloadWorkers bounds concurrent DB transactions for async Eval payload persistence.
	DefaultEvalPayloadWorkers = 2
	// DefaultEvalPayloadWriteTimeout bounds a single background DB persistence attempt.
	DefaultEvalPayloadWriteTimeout = 5 * time.Second

	evalPayloadOutcomeEnqueued      = "enqueued"
	evalPayloadOutcomePersisted     = "persisted"
	evalPayloadOutcomeFenced        = "fenced"
	evalPayloadOutcomeDroppedFull   = "dropped_full"
	evalPayloadOutcomeDroppedClosed = "dropped_closed"
	evalPayloadOutcomeError         = "error"
)

// AsyncEvalPayloadQueueOptions configures the bounded non-blocking Gateway Eval payload queue.
type AsyncEvalPayloadQueueOptions struct {
	Sink         EvalPayloadSink
	Metrics      *ModelGatewayMetrics
	Logger       *slog.Logger
	Capacity     int
	MaxBytes     int64
	Workers      int
	WriteTimeout time.Duration
}

// EvalPayloadQueueStats is a point-in-time snapshot of bounded queue counters and live occupancy.
type EvalPayloadQueueStats struct {
	Enqueued      int64
	Persisted     int64
	Fenced        int64
	DroppedFull   int64
	DroppedClosed int64
	Errors        int64
	QueuedItems   int
	QueuedBytes   int64
}

// AsyncEvalPayloadQueue decouples Gateway /m/ inference latency and client-disconnect cancellation
// from Eval trial payload persistence (D-144 M4).
//
// Security & reliability invariants:
//   - Non-blocking on the hot path: saturated queues drop fail-closed and never stall /m/ traffic.
//   - Hard memory bounds: enforces both item Capacity and scrubbed-body MaxBytes caps.
//   - Strict mTLS attribution: non-instance callers (e.g. virtual keys) are rejected before queueing.
//   - Lazy workers: spawns zero goroutines until the first eligible event is enqueued.
//   - Preserves D-142/D-144 3-level epoch fencing: workers delegate to Sink (eval.Service) with all
//     3 request-start epochs intact so late async writes after a switch-off/purge never resurrect data.
//   - Never logs request/response plaintext bodies or secrets.
type AsyncEvalPayloadQueue struct {
	sink         EvalPayloadSink
	metrics      *ModelGatewayMetrics
	logger       *slog.Logger
	capacity     int
	maxBytes     int64
	workers      int
	writeTimeout time.Duration

	mu          sync.Mutex
	started     bool
	closed      bool
	queuedItems int
	queuedBytes int64
	ch          chan EvalTrialPayloadEvent
	done        chan struct{}
	cancelWork  context.CancelFunc
	wg          sync.WaitGroup

	enqueued      atomic.Int64
	persisted     atomic.Int64
	fenced        atomic.Int64
	droppedFull   atomic.Int64
	droppedClosed atomic.Int64
	errors        atomic.Int64
}

var _ EvalPayloadSink = (*AsyncEvalPayloadQueue)(nil)

// NewAsyncEvalPayloadQueue creates a bounded async EvalPayloadSink decorator.
func NewAsyncEvalPayloadQueue(opts AsyncEvalPayloadQueueOptions) *AsyncEvalPayloadQueue {
	capacity := opts.Capacity
	if capacity < 1 {
		capacity = DefaultEvalPayloadQueueCapacity
	}
	maxBytes := opts.MaxBytes
	if maxBytes < 1 {
		maxBytes = DefaultEvalPayloadQueueMaxBytes
	}
	workers := opts.Workers
	if workers < 1 {
		workers = DefaultEvalPayloadWorkers
	}
	writeTimeout := opts.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = DefaultEvalPayloadWriteTimeout
	}
	return &AsyncEvalPayloadQueue{
		sink:         opts.Sink,
		metrics:      opts.Metrics,
		logger:       opts.Logger,
		capacity:     capacity,
		maxBytes:     maxBytes,
		workers:      workers,
		writeTimeout: writeTimeout,
	}
}

func evalPayloadEventBytes(ev EvalTrialPayloadEvent) int64 {
	return int64(len(ev.RequestBody) + len(ev.ResponseBody))
}

// RecordEvalTrialPayload enqueues ev without blocking inference and detaches persistence from the
// HTTP request context so client disconnects after receiving the response do not cancel DB writes.
// Returns (true, nil) when accepted into the queue, or (false, nil) when dropped or ineligible.
func (q *AsyncEvalPayloadQueue) RecordEvalTrialPayload(_ context.Context, ev EvalTrialPayloadEvent) (bool, error) {
	return q.Enqueue(ev), nil
}

// Enqueue submits an Eval trial payload to the bounded background workers without blocking.
// Returns true if accepted, false if ineligible (non-instance caller), saturated, or closed.
func (q *AsyncEvalPayloadQueue) Enqueue(ev EvalTrialPayloadEvent) bool {
	if q == nil || q.sink == nil {
		return false
	}
	// Defense-in-depth: virtual keys and non-mTLS callers must never consume Eval queue slots (D-144).
	if ev.CallerKind != domain.LLMCallerInstance {
		return false
	}

	itemBytes := evalPayloadEventBytes(ev)

	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		q.droppedClosed.Add(1)
		q.metrics.evalPayloadEvent(evalPayloadOutcomeDroppedClosed)
		return false
	}
	if q.queuedItems >= q.capacity || q.queuedBytes+itemBytes > q.maxBytes {
		depth, bytes := q.queuedItems, q.queuedBytes
		q.mu.Unlock()
		n := q.droppedFull.Add(1)
		q.metrics.evalPayloadEvent(evalPayloadOutcomeDroppedFull)
		if q.logger != nil && (n == 1 || n%100 == 0) {
			q.logger.Warn("eval payload async queue saturated; dropping payload event",
				"tenant_id", ev.TenantID,
				"trial_id", ev.TrialID,
				"request_id", ev.RequestID,
				"dropped_total", n,
				"queue_depth", depth,
				"queue_bytes", bytes,
				"capacity", q.capacity,
				"max_bytes", q.maxBytes,
			)
		}
		return false
	}
	if !q.started {
		q.started = true
		q.ch = make(chan EvalTrialPayloadEvent, q.capacity)
		q.done = make(chan struct{})
		workerCtx, cancelWork := context.WithCancel(context.Background())
		q.cancelWork = cancelWork
		q.wg.Add(q.workers)
		for range q.workers {
			go q.workerLoop(workerCtx)
		}
		go func() {
			q.wg.Wait()
			close(q.done)
		}()
	}

	select {
	case q.ch <- ev:
		q.queuedItems++
		q.queuedBytes += itemBytes
		q.metrics.evalPayloadQueueState(q.queuedItems, q.queuedBytes)
		q.mu.Unlock()
		q.enqueued.Add(1)
		q.metrics.evalPayloadEvent(evalPayloadOutcomeEnqueued)
		return true
	default:
		// Defensive fallback: should never be reached because queuedItems < capacity under q.mu.
		depth, bytes := q.queuedItems, q.queuedBytes
		q.mu.Unlock()
		q.droppedFull.Add(1)
		q.metrics.evalPayloadEvent(evalPayloadOutcomeDroppedFull)
		if q.logger != nil {
			q.logger.Warn("eval payload async queue channel full; dropping payload event",
				"tenant_id", ev.TenantID, "trial_id", ev.TrialID, "request_id", ev.RequestID,
				"queue_depth", depth, "queue_bytes", bytes)
		}
		return false
	}
}

func (q *AsyncEvalPayloadQueue) workerLoop(workerCtx context.Context) {
	defer q.wg.Done()
	for ev := range q.ch {
		itemBytes := evalPayloadEventBytes(ev)
		q.releaseQueued(itemBytes)
		if workerCtx.Err() != nil {
			q.droppedClosed.Add(1)
			q.metrics.evalPayloadEvent(evalPayloadOutcomeDroppedClosed)
			continue
		}
		q.persistOne(workerCtx, ev)
	}
}

func (q *AsyncEvalPayloadQueue) releaseQueued(itemBytes int64) {
	q.mu.Lock()
	if q.queuedItems > 0 {
		q.queuedItems--
	}
	q.queuedBytes -= itemBytes
	if q.queuedBytes < 0 {
		q.queuedBytes = 0
	}
	q.metrics.evalPayloadQueueState(q.queuedItems, q.queuedBytes)
	q.mu.Unlock()
}

func (q *AsyncEvalPayloadQueue) persistOne(workerCtx context.Context, ev EvalTrialPayloadEvent) {
	ctx, cancel := context.WithTimeout(workerCtx, q.writeTimeout)
	defer cancel()
	recorded, err := q.sink.RecordEvalTrialPayload(ctx, ev)
	if err != nil {
		q.errors.Add(1)
		q.metrics.evalPayloadEvent(evalPayloadOutcomeError)
		if q.logger != nil {
			// Metadata only: never log RequestBody or ResponseBody.
			q.logger.WarnContext(ctx, "async persist eval trial payload failed",
				"tenant_id", ev.TenantID,
				"trial_id", ev.TrialID,
				"request_id", ev.RequestID,
				"error", err,
			)
		}
		return
	}
	if recorded {
		q.persisted.Add(1)
		q.metrics.evalPayloadEvent(evalPayloadOutcomePersisted)
		return
	}
	q.fenced.Add(1)
	q.metrics.evalPayloadEvent(evalPayloadOutcomeFenced)
}

// Close stops accepting new events and drains buffered payloads up to ctx deadline.
// If ctx expires before draining finishes, in-flight worker writes are canceled immediately
// so workers exit without leaking goroutines, and ctx.Err() is returned. Safe to call repeatedly.
func (q *AsyncEvalPayloadQueue) Close(ctx context.Context) error {
	if q == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	q.mu.Lock()
	alreadyClosed := q.closed
	if !alreadyClosed {
		q.closed = true
		if q.started {
			close(q.ch)
		}
	}
	started := q.started
	done := q.done
	cancelWork := q.cancelWork
	q.mu.Unlock()

	if !started {
		return nil
	}

	select {
	case <-done:
		cancelWork()
		return nil
	default:
	}

	select {
	case <-done:
		cancelWork()
		return nil
	case <-ctx.Done():
		cancelWork()
		return ctx.Err()
	}
}

// Stats returns a point-in-time snapshot of queue counters and live occupancy.
func (q *AsyncEvalPayloadQueue) Stats() EvalPayloadQueueStats {
	if q == nil {
		return EvalPayloadQueueStats{}
	}
	q.mu.Lock()
	depth, bytes := q.queuedItems, q.queuedBytes
	q.mu.Unlock()
	return EvalPayloadQueueStats{
		Enqueued:      q.enqueued.Load(),
		Persisted:     q.persisted.Load(),
		Fenced:        q.fenced.Load(),
		DroppedFull:   q.droppedFull.Load(),
		DroppedClosed: q.droppedClosed.Load(),
		Errors:        q.errors.Load(),
		QueuedItems:   depth,
		QueuedBytes:   bytes,
	}
}
