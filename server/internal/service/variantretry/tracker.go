// Package variantretry encapsulates bounded retry/backoff and in-flight cancellation
// fencing for modular runtime variant synthesis attempts (D-143).
//
// It intentionally contains no database or network dependencies: callers resolve
// build queue state externally and pass a QueueStatus verdict into ObserveFailure,
// receiving a mutually exclusive RecordOutcome enum (making illegal states like
// recorded=true && cancelled=true unrepresentable).
package variantretry

import (
	"sync"
	"time"
)

// DefaultMaxAge bounds how long retry backoff state can live in memory before sweep pruning.
const DefaultMaxAge = 24 * time.Hour

// Token identifies a single in-flight synthesis attempt for a build ID.
type Token uint64

// State tracks bounded retry backoff for one queued build.
type State struct {
	TenantID     string
	Attempts     int
	FirstAttempt time.Time
	NextRetry    time.Time
}

// QueueStatus represents the externally observed database queue state of a build.
type QueueStatus uint8

const (
	// QueueUnknown indicates the database status check failed or was inconclusive.
	QueueUnknown QueueStatus = iota
	// QueueStillQueued confirms the build is still queued and eligible for retry backoff.
	QueueStillQueued
	// QueueNotQueued confirms the build left queued (cancelled, started, failed, or deleted).
	QueueNotQueued
)

// RecordOutcome is a mutually exclusive verdict returned by ObserveFailure.
type RecordOutcome uint8

const (
	// OutcomeRecorded means next retry state was persisted in memory for future dispatch.
	OutcomeRecorded RecordOutcome = iota
	// OutcomeCancelled means the build was cancelled (locally during synthesis or remotely in DB)
	// and all in-memory retry/in-flight state has been cleared.
	OutcomeCancelled
	// OutcomeUnknownStatus means queue state could not be confirmed; no new entry was inserted
	// and any pre-existing backoff state was preserved untouched.
	OutcomeUnknownStatus
)

// IdleEntry identifies a tracked build that currently has no in-flight synthesis attempt,
// returned by ExpireAndListIdle so callers can check remote DB state outside the lock.
type IdleEntry struct {
	BuildID  string
	TenantID string
}

// Backoff returns the retry delay for a 1-indexed synthesis failure attempt.
func Backoff(attempt int) time.Duration {
	switch attempt {
	case 1:
		return 30 * time.Second
	case 2:
		return 2 * time.Minute
	default:
		return 5 * time.Minute
	}
}

// Tracker manages thread-safe retry backoff and in-flight cancellation fencing for builds.
// A zero-value Tracker is ready to use (defaults to DefaultMaxAge).
type Tracker struct {
	mu       sync.Mutex
	maxAge   time.Duration
	fails    map[string]State
	inFlight map[string]Token
	seq      uint64
}

// New returns a Tracker with the given max entry age (defaults to DefaultMaxAge if <= 0).
func New(maxAge time.Duration) *Tracker {
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	return &Tracker{
		maxAge:   maxAge,
		fails:    map[string]State{},
		inFlight: map[string]Token{},
	}
}

func (t *Tracker) ageLimit() time.Duration {
	if t.maxAge > 0 {
		return t.maxAge
	}
	return DefaultMaxAge
}

// Lookup returns the current retry state for buildID, if any.
func (t *Tracker) Lookup(buildID string) (State, bool) {
	if t == nil {
		return State{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st, ok := t.fails[buildID]
	return st, ok
}

// Seed injects a retry state directly (intended for deterministic tests).
func (t *Tracker) Seed(buildID string, st State) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.fails == nil {
		t.fails = map[string]State{}
	}
	t.fails[buildID] = st
}

// Begin registers a new in-flight synthesis attempt for buildID and returns its fencing token.
func (t *Tracker) Begin(buildID string) Token {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.inFlight == nil {
		t.inFlight = map[string]Token{}
	}
	t.seq++
	tok := Token(t.seq)
	t.inFlight[buildID] = tok
	return tok
}

// End clears the in-flight marker if it still matches tok.
func (t *Tracker) End(buildID string, tok Token) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.inFlight[buildID] == tok {
		delete(t.inFlight, buildID)
	}
	t.mu.Unlock()
}

// Cancel deletes all backoff and in-flight fencing state for buildID.
// Any in-flight attempt observing failure afterwards will see OutcomeCancelled.
func (t *Tracker) Cancel(buildID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.fails, buildID)
	delete(t.inFlight, buildID)
	t.mu.Unlock()
}

// ObserveFailure applies the mutually exclusive retry state transition after a failed synthesis:
//   - QueueNotQueued -> clears state and returns OutcomeCancelled.
//   - Local cancel/superseded attempt (tok != 0 && current in-flight token != tok) -> clears state and returns OutcomeCancelled.
//   - QueueUnknown -> does not insert a new entry and preserves any existing state, returning OutcomeUnknownStatus.
//   - QueueStillQueued -> records next state and returns OutcomeRecorded.
func (t *Tracker) ObserveFailure(buildID string, tok Token, status QueueStatus, next State, now time.Time) RecordOutcome {
	if status == QueueNotQueued {
		t.Cancel(buildID)
		return OutcomeCancelled
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.fails == nil {
		t.fails = map[string]State{}
	}
	t.pruneExpiredLocked(now)
	if tok != 0 && t.inFlight[buildID] != tok {
		delete(t.fails, buildID)
		return OutcomeCancelled
	}
	if status != QueueStillQueued {
		return OutcomeUnknownStatus
	}
	t.fails[buildID] = next
	return OutcomeRecorded
}

// ExpireAndListIdle removes expired entries and returns non-in-flight entries with a TenantID
// so callers can reconcile remote cancellations outside the lock.
func (t *Tracker) ExpireAndListIdle(now time.Time) []IdleEntry {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneExpiredLocked(now)
	if len(t.fails) == 0 {
		return nil
	}
	out := make([]IdleEntry, 0, len(t.fails))
	for id, st := range t.fails {
		if _, active := t.inFlight[id]; active {
			continue
		}
		if st.TenantID != "" {
			out = append(out, IdleEntry{BuildID: id, TenantID: st.TenantID})
		}
	}
	return out
}

func (t *Tracker) pruneExpiredLocked(now time.Time) {
	limit := t.ageLimit()
	for id, st := range t.fails {
		if !st.FirstAttempt.IsZero() && now.Sub(st.FirstAttempt) > limit {
			delete(t.fails, id)
		}
	}
}
