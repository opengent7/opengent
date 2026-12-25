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
	deadline  time.Time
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
		if entry.removed {
			m.mu.Unlock()
			return
		}
		entry.removed = true
		delete(m.entries, entry)
		m.stopTimerIfEmptyLocked()
		m.mu.Unlock()
	}
}

func (m *streamMonitor) stopTimerIfEmptyLocked() {
	if len(m.entries) != 0 {
		return
	}
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.scheduled = false
	m.fireAt = time.Time{}
	m.timerGen++
}

type dueStream struct {
	entry    *monitoredStream
	deadline time.Time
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
		due      []dueStream
		expired  []*monitoredStream
		earliest time.Time
	)
	for entry := range m.entries {
		if entry.ctx().Err() != nil {
			entry.removed = true
			delete(m.entries, entry)
			continue
		}
		if entry.inFlight {
			if !now.Before(entry.deadline) {
				entry.removed = true
				delete(m.entries, entry)
				expired = append(expired, entry)
				continue
			}
			if earliest.IsZero() || entry.deadline.Before(earliest) {
				earliest = entry.deadline
			}
			continue
		}
		if !now.Before(entry.nextCheck) {
			deadline := entry.nextCheck.Add(routeRecheckTimeout)
			if !now.Before(deadline) {
				entry.removed = true
				delete(m.entries, entry)
				expired = append(expired, entry)
				continue
			}
			entry.inFlight = true
			entry.deadline = deadline
			due = append(due, dueStream{
				entry:    entry,
				deadline: deadline,
			})
			if earliest.IsZero() || deadline.Before(earliest) {
				earliest = deadline
			}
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

	for _, entry := range expired {
		m.revokeEntry(entry, context.DeadlineExceeded)
	}

	if len(due) == 0 {
		return
	}
	if len(due) == 1 {
		m.recheckEntry(due[0].entry, due[0].deadline)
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
			m.recheckEntry(due[i].entry, due[i].deadline)
		}
	}
	for range workers - 1 {
		go runWorker()
	}
	runWorker()
}

func (m *streamMonitor) revokeEntry(entry *monitoredStream, err error) {
	ctx := entry.ctx()
	if ctx.Err() != nil {
		return
	}
	if m.logger != nil {
		m.logger.WarnContext(ctx, m.logMsg, "instance_id", entry.route.InstanceID, "user_id", entry.route.UserID, "code", errs.From(err).Code)
	}
	entry.cancel(&streamRevokedError{err: err})
}

func (m *streamMonitor) recheckEntry(entry *monitoredStream, deadline time.Time) {
	ctx := entry.ctx()
	m.mu.Lock()
	removed := entry.removed
	if !removed && ctx.Err() != nil {
		entry.removed = true
		delete(m.entries, entry)
		m.stopTimerIfEmptyLocked()
		removed = true
	}
	m.mu.Unlock()
	if removed {
		return
	}
	var err error
	if !time.Now().Before(deadline) {
		err = context.DeadlineExceeded
	} else {
		err = recheckRouteWithDeadline(ctx, m.authorizer, m.streams, entry.route, deadline)
	}
	if err != nil {
		m.mu.Lock()
		removed = entry.removed
		entry.removed = true
		delete(m.entries, entry)
		m.stopTimerIfEmptyLocked()
		m.mu.Unlock()
		if removed {
			return
		}
		m.revokeEntry(entry, err)
		return
	}
	now := time.Now()
	m.mu.Lock()
	stillActive := !entry.removed && ctx.Err() == nil
	if stillActive {
		entry.inFlight = false
		entry.deadline = time.Time{}
		entry.nextCheck = now.Add(m.interval)
		m.ensureScheduledLocked(now, entry.nextCheck)
	} else if !entry.removed {
		entry.removed = true
		delete(m.entries, entry)
		m.stopTimerIfEmptyLocked()
	}
	m.mu.Unlock()
	if stillActive && m.onSuccess != nil && ctx.Err() == nil {
		m.onSuccess(entry.route)
	}
}
