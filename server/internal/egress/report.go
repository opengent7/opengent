package egress

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
)

const (
	ReasonUnknownClient   = "unknown_client"
	ReasonDNSNotAllowed   = "dns_not_allowed"
	ReasonNoTarget        = "no_target_host"
	ReasonDomainNotAllow  = "domain_not_allowed"
	ReasonAddressNotAllow = "address_not_allowed"
	ReasonResolveFailed   = "resolve_failed"
)

const defaultLogReporterQueueSize = 1024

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
	logger  *slog.Logger
	ch      chan BlockEvent
	stopCh  chan struct{}
	doneCh  chan struct{}
	stop    sync.Once
	dropped atomic.Uint64
}

func newAsyncBlockLogger(ctx context.Context, logger *slog.Logger, queueSize int) *asyncBlockLogger {
	if ctx == nil {
		ctx = context.Background()
	}
	if queueSize <= 0 {
		queueSize = defaultLogReporterQueueSize
	}
	a := &asyncBlockLogger{
		logger: logger,
		ch:     make(chan BlockEvent, queueSize),
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	go a.run(ctx)
	return a
}

func (a *asyncBlockLogger) enqueue(e BlockEvent) {
	select {
	case <-a.stopCh:
		return
	case <-a.doneCh:
		return
	default:
	}
	select {
	case a.ch <- e:
	case <-a.stopCh:
	case <-a.doneCh:
	default:
		a.dropped.Add(1)
	}
}

func (a *asyncBlockLogger) run(ctx context.Context) {
	defer close(a.doneCh)
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.stopCh:
			return
		case e := <-a.ch:
			logBlockedEvent(a.logger, e)
		}
	}
}

func (a *asyncBlockLogger) close() {
	a.stop.Do(func() {
		close(a.stopCh)
	})
	<-a.doneCh
}

type LogReporter struct {
	Logger *slog.Logger
	async  *asyncBlockLogger
}

func NewAsyncLogReporter(ctx context.Context, logger *slog.Logger) *LogReporter {
	r := &LogReporter{Logger: logger}
	r.Start(ctx)
	return r
}

func (r *LogReporter) Start(ctx context.Context) {
	if r == nil || r.Logger == nil || r.async != nil {
		return
	}
	r.async = newAsyncBlockLogger(ctx, r.Logger, defaultLogReporterQueueSize)
}

func (r *LogReporter) Close() {
	if r == nil || r.async == nil {
		return
	}
	r.async.close()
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
