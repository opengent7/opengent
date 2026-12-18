package variantretry

import (
	"sync"
	"time"
)

const DefaultMaxAge = 24 * time.Hour

type Token uint64

type State struct {
	TenantID     string
	Attempts     int
	FirstAttempt time.Time
	NextRetry    time.Time
}

type QueueStatus uint8

const (
	QueueUnknown QueueStatus = iota
	QueueStillQueued
	QueueNotQueued
)

type RecordOutcome uint8

const (
	OutcomeRecorded RecordOutcome = iota
	OutcomeCancelled
	OutcomeUnknownStatus
)

type IdleEntry struct {
	BuildID  string
	TenantID string
}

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

type Tracker struct {
	mu       sync.Mutex
	maxAge   time.Duration
	fails    map[string]State
	inFlight map[string]Token
	seq      uint64
}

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

func (t *Tracker) Lookup(buildID string) (State, bool) {
	if t == nil {
		return State{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st, ok := t.fails[buildID]
	return st, ok
}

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

func (t *Tracker) Cancel(buildID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.fails, buildID)
	delete(t.inFlight, buildID)
	t.mu.Unlock()
}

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
