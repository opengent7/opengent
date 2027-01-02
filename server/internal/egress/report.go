package egress

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ReasonUnknownClient   = "unknown_client"
	ReasonDNSNotAllowed   = "dns_not_allowed"
	ReasonNoTarget        = "no_target_host"
	ReasonDomainNotAllow  = "domain_not_allowed"
	ReasonAddressNotAllow = "address_not_allowed"
	ReasonResolveFailed   = "resolve_failed"
)

const (
	defaultLogReporterQueueSize      = 1024
	defaultLogReporterShutdownBudget = 100 * time.Millisecond
	defaultLogReporterDropLogPeriod  = 30 * time.Second
)

type BlockEvent struct {
	Client   Client
	ClientIP netip.Addr
	Host     string
	Addr     netip.Addr
	Port     uint16
	Reason   string
}

type Reporter interface {
	Blocked(e BlockEvent)
}

type asyncBlockLogger struct {
	logger         *slog.Logger
	shutdownBudget time.Duration
	dropLogPeriod  time.Duration

	mu      sync.RWMutex
	closed  bool
	ch      chan BlockEvent
	stopCh  chan struct{}
	doneCh  chan struct{}
	stop    sync.Once
	logged  atomic.Uint64
	dropped atomic.Uint64
}

func newAsyncBlockLogger(
	ctx context.Context,
	logger *slog.Logger,
	queueSize int,
	shutdownBudget time.Duration,
	dropLogPeriod time.Duration,
) *asyncBlockLogger {
	if ctx == nil {
		ctx = context.Background()
	}
	if queueSize <= 0 {
		queueSize = defaultLogReporterQueueSize
	}
	if shutdownBudget < 0 {
		shutdownBudget = 0
	}
	if dropLogPeriod <= 0 {
		dropLogPeriod = defaultLogReporterDropLogPeriod
	}
	a := &asyncBlockLogger{
		logger:         logger,
		shutdownBudget: shutdownBudget,
		dropLogPeriod:  dropLogPeriod,
		ch:             make(chan BlockEvent, queueSize),
		stopCh:         make(chan struct{}),
		doneCh:         make(chan struct{}),
	}
	stopCtx := context.AfterFunc(ctx, a.beginClose)
	go a.run(stopCtx)
	return a
}

func (a *asyncBlockLogger) beginClose() {
	a.stop.Do(func() {
		a.mu.Lock()
		a.closed = true
		close(a.ch)
		close(a.stopCh)
		a.mu.Unlock()
	})
}

func (a *asyncBlockLogger) isClosing() bool {
	select {
	case <-a.stopCh:
		return true
	default:
		return false
	}
}

func (a *asyncBlockLogger) enqueue(e BlockEvent) {
	a.mu.RLock()
	if a.closed {
		a.mu.RUnlock()
		a.dropped.Add(1)
		return
	}
	select {
	case a.ch <- e:
	default:
		a.dropped.Add(1)
	}
	a.mu.RUnlock()
}

func (a *asyncBlockLogger) run(stopCtx func() bool) {
	defer close(a.doneCh)
	defer stopCtx()

	var reportedDropped uint64
	lastDropLog := time.Now()
	for {
		select {
		case e, ok := <-a.ch:
			if !ok {
				a.logRemainingDropped(reportedDropped)
				return
			}
			if a.isClosing() {
				a.drainOnShutdown(&e, reportedDropped)
				return
			}
			logBlockedEvent(a.logger, e)
			a.logged.Add(1)
			if curDropped := a.dropped.Load(); curDropped > reportedDropped && time.Since(lastDropLog) >= a.dropLogPeriod {
				delta := curDropped - reportedDropped
				a.logger.Warn("egress block logs dropped", "dropped", delta, "total_dropped", curDropped)
				reportedDropped = curDropped
				lastDropLog = time.Now()
			}
		case <-a.stopCh:
			a.drainOnShutdown(nil, reportedDropped)
			return
		}
	}
}

func (a *asyncBlockLogger) drainOnShutdown(first *BlockEvent, reportedDropped uint64) {
	deadline := time.Now().Add(a.shutdownBudget)
	handle := func(e BlockEvent) {
		if a.shutdownBudget > 0 && time.Now().Before(deadline) {
			logBlockedEvent(a.logger, e)
			a.logged.Add(1)
			return
		}
		a.dropped.Add(1)
	}
	if first != nil {
		handle(*first)
	}
	for e := range a.ch {
		handle(e)
	}
	a.logRemainingDropped(reportedDropped)
}

func (a *asyncBlockLogger) logRemainingDropped(reportedDropped uint64) {
	if curDropped := a.dropped.Load(); curDropped > reportedDropped {
		a.logger.Warn("egress block logs dropped", "dropped", curDropped-reportedDropped, "total_dropped", curDropped)
	}
}

func (a *asyncBlockLogger) close() {
	a.beginClose()
	<-a.doneCh
}

type LogReporter struct {
	Logger *slog.Logger
	async  *asyncBlockLogger
}

func NewAsyncLogReporter(ctx context.Context, logger *slog.Logger) *LogReporter {
	return newAsyncLogReporterWithOptions(
		ctx,
		logger,
		defaultLogReporterQueueSize,
		defaultLogReporterShutdownBudget,
		defaultLogReporterDropLogPeriod,
	)
}

func newAsyncLogReporterWithOptions(
	ctx context.Context,
	logger *slog.Logger,
	queueSize int,
	shutdownBudget time.Duration,
	dropLogPeriod time.Duration,
) *LogReporter {
	if logger == nil {
		return &LogReporter{}
	}
	return &LogReporter{
		Logger: logger,
		async:  newAsyncBlockLogger(ctx, logger, queueSize, shutdownBudget, dropLogPeriod),
	}
}

func (r *LogReporter) Close() {
	if r == nil || r.async == nil {
		return
	}
	r.async.close()
}

func (r LogReporter) Logged() uint64 {
	if r.async == nil {
		return 0
	}
	return r.async.logged.Load()
}

func (r LogReporter) Dropped() uint64 {
	if r.async == nil {
		return 0
	}
	return r.async.dropped.Load()
}

func (r LogReporter) Blocked(e BlockEvent) {
	if r.async != nil {
		r.async.enqueue(e)
		return
	}
	if r.Logger == nil {
		return
	}
	logBlockedEvent(r.Logger, e)
}

func logBlockedEvent(logger *slog.Logger, e BlockEvent) {
	attrs := []any{"reason", e.Reason, "instance_id", e.Client.InstanceID, "tenant_id", e.Client.TenantID, "host", e.Host, "port", e.Port}
	if e.Addr.IsValid() {
		attrs = append(attrs, "addr", e.Addr.String())
	}
	if e.ClientIP.IsValid() {
		attrs = append(attrs, "client_ip", e.ClientIP.String())
	}
	logger.Info("egress blocked", attrs...)
}
