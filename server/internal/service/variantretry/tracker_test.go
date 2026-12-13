package variantretry

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func TestTrackerCancelFencesInFlightAttempt(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	tr := New(DefaultMaxAge)

	tok := tr.Begin("cib_1")
	defer tr.End("cib_1", tok)

	tr.Cancel("cib_1")

	outcome := tr.ObserveFailure("cib_1", tok, QueueStillQueued, State{
		TenantID:     "tnt_1",
		Attempts:     1,
		FirstAttempt: now,
		NextRetry:    now.Add(Backoff(1)),
	}, now)
	if outcome != OutcomeCancelled {
		t.Fatalf("outcome = %v, want OutcomeCancelled", outcome)
	}
	if _, ok := tr.Lookup("cib_1"); ok {
		t.Fatal("cancelled build must not retain backoff state")
	}
}

func TestTrackerUnknownStatusNeverInsertsAndPreservesExisting(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	existing := State{
		TenantID:     "tnt_1",
		Attempts:     2,
		FirstAttempt: now.Add(-2 * time.Minute),
		NextRetry:    now.Add(1 * time.Minute),
	}
	tr := New(DefaultMaxAge)
	tr.Seed("cib_existing", existing)

	tokNew := tr.Begin("cib_new")
	defer tr.End("cib_new", tokNew)
	if got := tr.ObserveFailure("cib_new", tokNew, QueueUnknown, State{TenantID: "tnt_1", Attempts: 1, FirstAttempt: now}, now); got != OutcomeUnknownStatus {
		t.Fatalf("new build outcome = %v, want OutcomeUnknownStatus", got)
	}
	if _, ok := tr.Lookup("cib_new"); ok {
		t.Fatal("QueueUnknown must not insert a new entry")
	}

	tokExist := tr.Begin("cib_existing")
	defer tr.End("cib_existing", tokExist)
	if got := tr.ObserveFailure("cib_existing", tokExist, QueueUnknown, State{TenantID: "tnt_1", Attempts: 3, FirstAttempt: existing.FirstAttempt}, now); got != OutcomeUnknownStatus {
		t.Fatalf("existing build outcome = %v, want OutcomeUnknownStatus", got)
	}
	got, ok := tr.Lookup("cib_existing")
	if !ok || got != existing {
		t.Fatalf("QueueUnknown must preserve existing state: got ok=%v state=%+v want=%+v", ok, got, existing)
	}
}

func TestTrackerExpireAndListIdleSkipsInFlight(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	tr := New(DefaultMaxAge)
	tr.Seed("cib_old", State{TenantID: "tnt_1", Attempts: 2, FirstAttempt: now.Add(-25 * time.Hour)})
	tr.Seed("cib_idle", State{TenantID: "tnt_1", Attempts: 1, FirstAttempt: now.Add(-10 * time.Minute)})
	tr.Seed("cib_active", State{TenantID: "tnt_1", Attempts: 1, FirstAttempt: now.Add(-5 * time.Minute)})
	tok := tr.Begin("cib_active")
	defer tr.End("cib_active", tok)

	idle := tr.ExpireAndListIdle(now)
	if _, ok := tr.Lookup("cib_old"); ok {
		t.Fatal("expired entry cib_old must be pruned")
	}
	if len(idle) != 1 || idle[0].BuildID != "cib_idle" {
		t.Fatalf("idle = %+v, want only cib_idle", idle)
	}
}

func TestTrackerConcurrentRaceSafety(_ *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	tr := New(DefaultMaxAge)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			id := fmt.Sprintf("cib_%d", worker%3)
			for step := range 50 {
				tok := tr.Begin(id)
				switch step % 4 {
				case 0:
					tr.ObserveFailure(id, tok, QueueStillQueued, State{
						TenantID: "tnt_1", Attempts: step + 1, FirstAttempt: now, NextRetry: now.Add(Backoff(step + 1)),
					}, now)
				case 1:
					tr.Cancel(id)
					tr.ObserveFailure(id, tok, QueueStillQueued, State{TenantID: "tnt_1", Attempts: 1, FirstAttempt: now}, now)
				case 2:
					tr.ObserveFailure(id, tok, QueueUnknown, State{TenantID: "tnt_1", Attempts: 1, FirstAttempt: now}, now)
				default:
					tr.ObserveFailure(id, tok, QueueNotQueued, State{TenantID: "tnt_1", Attempts: 1, FirstAttempt: now}, now)
				}
				tr.End(id, tok)
				_ = tr.ExpireAndListIdle(now)
			}
		}(i)
	}
	wg.Wait()
}

func TestTrackerStateMachineInvariants(t *testing.T) {
	base := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	proptest.RunStateMachine(t, 60, 35, func(_ *proptest.Gen) proptest.Machine {
		return &trackerModel{
			tr:        New(DefaultMaxAge),
			now:       base,
			modelFail: map[string]State{},
			modelTok:  map[string]Token{},
			savedTok:  map[string]Token{},
		}
	})
}

type trackerModel struct {
	tr        *Tracker
	now       time.Time
	modelFail map[string]State
	modelTok  map[string]Token
	savedTok  map[string]Token
}

func (m *trackerModel) Step(g *proptest.Gen) proptest.Action {
	id := fmt.Sprintf("cib_%d", g.Int(0, 2))
	switch g.Int(0, 5) {
	case 0:
		return proptest.Action{Name: "begin:" + id, Run: func(*testing.T) {
			tok := m.tr.Begin(id)
			m.modelTok[id] = tok
			m.savedTok[id] = tok
		}}
	case 1:
		return proptest.Action{Name: "cancel:" + id, Run: func(*testing.T) {
			m.tr.Cancel(id)
			delete(m.modelFail, id)
			delete(m.modelTok, id)
		}}
	case 2:
		return proptest.Action{Name: "end:" + id, Run: func(*testing.T) {
			tok := m.savedTok[id]
			m.tr.End(id, tok)
			if m.modelTok[id] == tok {
				delete(m.modelTok, id)
			}
		}}
	case 3:
		st := proptest.OneOf(g, QueueUnknown, QueueStillQueued, QueueNotQueued)
		return proptest.Action{Name: fmt.Sprintf("observe:%s:%d", id, st), Run: func(t *testing.T) {
			tok := m.savedTok[id]
			next := State{TenantID: "tnt_1", Attempts: m.modelFail[id].Attempts + 1, FirstAttempt: m.now, NextRetry: m.now.Add(Backoff(1))}
			got := m.tr.ObserveFailure(id, tok, st, next, m.now)
			if st == QueueNotQueued {
				delete(m.modelFail, id)
				delete(m.modelTok, id)
				if got != OutcomeCancelled {
					t.Fatalf("QueueNotQueued outcome = %v, want OutcomeCancelled", got)
				}
				return
			}
			for k, v := range m.modelFail {
				if !v.FirstAttempt.IsZero() && m.now.Sub(v.FirstAttempt) > DefaultMaxAge {
					delete(m.modelFail, k)
				}
			}
			if tok != 0 && m.modelTok[id] != tok {
				delete(m.modelFail, id)
				if got != OutcomeCancelled {
					t.Fatalf("fenced token outcome = %v, want OutcomeCancelled", got)
				}
				return
			}
			if st != QueueStillQueued {
				if got != OutcomeUnknownStatus {
					t.Fatalf("QueueUnknown outcome = %v, want OutcomeUnknownStatus", got)
				}
				return
			}
			m.modelFail[id] = next
			if got != OutcomeRecorded {
				t.Fatalf("QueueStillQueued outcome = %v, want OutcomeRecorded", got)
			}
		}}
	case 4:
		return proptest.Action{Name: "advance_time", Run: func(*testing.T) {
			m.now = m.now.Add(6 * time.Hour)
		}}
	default:
		return proptest.Action{Name: "expire", Run: func(*testing.T) {
			_ = m.tr.ExpireAndListIdle(m.now)
			for k, v := range m.modelFail {
				if !v.FirstAttempt.IsZero() && m.now.Sub(v.FirstAttempt) > DefaultMaxAge {
					delete(m.modelFail, k)
				}
			}
		}}
	}
}

func (m *trackerModel) Check(t *testing.T) {
	for i := range 3 {
		id := fmt.Sprintf("cib_%d", i)
		got, gotOK := m.tr.Lookup(id)
		want, wantOK := m.modelFail[id]
		if gotOK != wantOK || (gotOK && got != want) {
			t.Fatalf("%s mismatch: got ok=%v state=%+v, want ok=%v state=%+v", id, gotOK, got, wantOK, want)
		}
	}
}
