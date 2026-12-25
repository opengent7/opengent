package gateway

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

const streamMonitorMaxWorkers = 16

type streamRevokedError struct {
	err error
}

func (e *streamRevokedError) Error() string {
	if e == nil || e.err == nil {
		return "stream authorization revoked"
	}
	return e.err.Error()
}

func (e *streamRevokedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

type monitoredStream struct {
	ctx       func() context.Context
	cancel    context.CancelCauseFunc
	route     Route
	nextCheck time.Time
	inFlight  bool
	removed   bool
}

type streamMonitor struct {
	interval   time.Duration
	authorizer Authorizer
	streams    StreamOpener
	logger     *slog.Logger
	logMsg     string
	onSuccess  func(Route)

	mu        sync.Mutex
	entries   map[*monitoredStream]struct{}
	scheduled bool
	fireAt    time.Time
	timer     *time.Timer
	timerGen  uint64
}

func (m *streamMonitor) minStep() time.Duration {
	step := min(m.interval/4, 250*time.Millisecond)
	if step < time.Millisecond {
		step = min(m.interval, time.Millisecond)
	}
	if step <= 0 {
		return time.Millisecond
	}
	return step
}

func (m *streamMonitor) register(ctx context.Context, cancel context.CancelCauseFunc, route Route) func() {
	if m == nil || m.authorizer == nil || m.interval <= 0 {
		return func() {}
	}
	now := time.Now()
	entry := &monitoredStream{
		ctx:       func() context.Context { return ctx },
		cancel:    cancel,
		route:     route,
		nextCheck: now.Add(m.interval),
	}
	m.mu.Lock()
	if m.entries == nil {
		m.entries = make(map[*monitoredStream]struct{})
	}
	m.entries[entry] = struct{}{}
	m.ensureScheduledLocked(now, entry.nextCheck)
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		entry.removed = true
		delete(m.entries, entry)
		m.mu.Unlock()
	}
}

func (m *streamMonitor) ensureScheduledLocked(now, target time.Time) {
	delay := target.Sub(now)
	if delay <= 0 {
		delay = m.minStep()
	}
	if !m.scheduled {
		m.timerGen++
		gen := m.timerGen
		m.scheduled = true
		m.fireAt = now.Add(delay)
		m.timer = time.AfterFunc(delay, func() { m.onTick(gen) })
		return
	}
	if target.Before(m.fireAt) {
		m.timerGen++
		gen := m.timerGen
		if m.timer != nil {
			m.timer.Stop()
		}
		m.fireAt = now.Add(delay)
		m.timer = time.AfterFunc(delay, func() { m.onTick(gen) })
	}
}

func (m *streamMonitor) onTick(gen uint64) {
	now := time.Now()
	m.mu.Lock()
	if !m.scheduled || m.timerGen != gen {
		m.mu.Unlock()
		return
	}
	m.scheduled = false
	m.timer = nil
	m.fireAt = time.Time{}

	var (
		due      []*monitoredStream
		earliest time.Time
	)
	for entry := range m.entries {
		if entry.ctx().Err() != nil {
			entry.removed = true
			delete(m.entries, entry)
			continue
		}
		if entry.inFlight {
			continue
		}
		if !now.Before(entry.nextCheck) {
			entry.inFlight = true
			due = append(due, entry)
			continue
		}
		if earliest.IsZero() || entry.nextCheck.Before(earliest) {
			earliest = entry.nextCheck
		}
	}
	if !earliest.IsZero() {
		target := earliest
		if minStep := m.minStep(); target.Sub(now) < minStep {
			target = now.Add(minStep)
		}
		m.ensureScheduledLocked(now, target)
	}
	m.mu.Unlock()

	if len(due) == 0 {
		return
	}
	if len(due) == 1 {
		m.recheckEntry(due[0])
		return
	}
	workers := min(len(due), streamMonitorMaxWorkers)
	var next atomic.Int64
	runWorker := func() {
		for {
			i := int(next.Add(1) - 1)
			if i >= len(due) {
				return
			}
			m.recheckEntry(due[i])
		}
	}
	for range workers - 1 {
		go runWorker()
	}
	runWorker()
}

func (m *streamMonitor) recheckEntry(entry *monitoredStream) {
	ctx := entry.ctx()
	if ctx.Err() != nil {
		m.mu.Lock()
		entry.removed = true
		delete(m.entries, entry)
		m.mu.Unlock()
		return
	}
	err := recheckRoute(ctx, m.authorizer, m.streams, entry.route)
	if err != nil {
		m.mu.Lock()
		entry.removed = true
		delete(m.entries, entry)
		m.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if m.logger != nil {
			m.logger.WarnContext(ctx, m.logMsg, "instance_id", entry.route.InstanceID, "user_id", entry.route.UserID, "code", errs.From(err).Code)
		}
		entry.cancel(&streamRevokedError{err: err})
		return
	}
	if m.onSuccess != nil && ctx.Err() == nil {
		m.onSuccess(entry.route)
	}
	now := time.Now()
	m.mu.Lock()
	if !entry.removed && ctx.Err() == nil {
		entry.inFlight = false
		entry.nextCheck = now.Add(m.interval)
		m.ensureScheduledLocked(now, entry.nextCheck)
	}
	m.mu.Unlock()
}
