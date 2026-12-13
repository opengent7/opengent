package faulty

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/provider"
)

// OpKind identifies a provider lifecycle operation targeted by a fault rule.
type OpKind string

const (
	OpEnsure     OpKind = "ensure"
	OpStop       OpKind = "stop"
	OpDelete     OpKind = "delete"
	OpNodeResult OpKind = "node_result"
)

// FaultAction enumerates deterministic fault modes injectable into lifecycle.Provider calls.
type FaultAction string

const (
	ActionPass      FaultAction = "pass"
	ActionDrop      FaultAction = "drop"
	ActionDuplicate FaultAction = "duplicate"
	ActionDelay     FaultAction = "delay"
	ActionError     FaultAction = "error"
	ActionReorder   FaultAction = "reorder"
)

// Rule defines a programmable fault injection rule consumed in order or probabilistically.
type Rule struct {
	Op     OpKind
	Action FaultAction
	Delay  time.Duration
	Err    error
	// Remaining limits how many times this rule triggers (0 = infinite when matched).
	Remaining int
}

// Event records every intercepted provider operation and fault applied for model-checking assertions.
type Event struct {
	Seq       int
	At        time.Time
	Op        OpKind
	AttemptID string
	Instance  string
	FenceSeq  uint64
	Action    FaultAction
	Err       error
}

// FakeClock provides deterministic time advancement without real wall-clock sleeps.
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func NewFakeClock(start time.Time) *FakeClock {
	return &FakeClock{now: start.UTC()}
}

func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *FakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

// NodeResultEvent represents an asynchronous node_result callback that can be dropped,
// duplicated, delayed, or reordered against fencing invariants.
type NodeResultEvent struct {
	AttemptID string
	FenceSeq  uint64
	Err       error
}

// Wrapper wraps lifecycle.Provider with deterministic fault injection (drop/duplicate/delay/reorder/error)
// and a fake clock for lifecycle fencing, drain-holder, and attempt_gate model checks (D-144 M1-T3).
type Wrapper struct {
	Inner lifecycle.Provider
	Clock *FakeClock
	// OnNodeResult delivers reordered/duplicated async node_result events during FlushNodeResults.
	OnNodeResult func(ctx context.Context, ev NodeResultEvent) error

	mu            sync.Mutex
	rng           *rand.Rand
	rules         []Rule
	trace         []Event
	pendingResult []NodeResultEvent
}

var _ lifecycle.Provider = (*Wrapper)(nil)

func New(inner lifecycle.Provider, clk *FakeClock, seed uint64) *Wrapper {
	if clk == nil {
		clk = NewFakeClock(time.Unix(1_800_000_000, 0))
	}
	return &Wrapper{
		Inner: inner,
		Clock: clk,
		rng:   rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), //nolint:gosec // deterministic simulation PRNG
	}
}

func (w *Wrapper) AddRule(r Rule) {
	w.mu.Lock()
	w.rules = append(w.rules, r)
	w.mu.Unlock()
}

func (w *Wrapper) ClearRules() {
	w.mu.Lock()
	w.rules = nil
	w.mu.Unlock()
}

func (w *Wrapper) Trace() []Event {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]Event, len(w.trace))
	copy(out, w.trace)
	return out
}

func (w *Wrapper) matchRule(op OpKind) (Rule, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.rules {
		if w.rules[i].Op != op {
			continue
		}
		rule := w.rules[i]
		if rule.Remaining > 0 {
			w.rules[i].Remaining--
			if w.rules[i].Remaining == 0 {
				w.rules = append(w.rules[:i], w.rules[i+1:]...)
			}
		}
		return rule, true
	}
	return Rule{}, false
}

func (w *Wrapper) record(op OpKind, attemptID, instID string, fenceSeq uint64, action FaultAction, err error) {
	w.mu.Lock()
	w.trace = append(w.trace, Event{
		Seq:       len(w.trace) + 1,
		At:        w.Clock.Now(),
		Op:        op,
		AttemptID: attemptID,
		Instance:  instID,
		FenceSeq:  fenceSeq,
		Action:    action,
		Err:       err,
	})
	w.mu.Unlock()
}

func (w *Wrapper) Ensure(ctx context.Context, r provider.EnsureRequest) error {
	return w.apply(ctx, OpEnsure, r.AttemptID, r.Instance.ID, r.FenceSeq, func() error {
		return w.Inner.Ensure(ctx, r)
	})
}

func (w *Wrapper) Stop(ctx context.Context, r provider.StopRequest) error {
	return w.apply(ctx, OpStop, r.AttemptID, r.Instance.ID, r.FenceSeq, func() error {
		return w.Inner.Stop(ctx, r)
	})
}

func (w *Wrapper) Delete(ctx context.Context, r provider.DeleteRequest) error {
	return w.apply(ctx, OpDelete, r.AttemptID, r.Instance.ID, r.FenceSeq, func() error {
		return w.Inner.Delete(ctx, r)
	})
}

func (w *Wrapper) Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error) {
	return w.Inner.Dial(ctx, inst, port)
}

func (w *Wrapper) Capabilities() provider.Capabilities {
	return w.Inner.Capabilities()
}

func (w *Wrapper) apply(_ context.Context, op OpKind, attemptID, instID string, fenceSeq uint64, fn func() error) error {
	rule, ok := w.matchRule(op)
	if !ok || rule.Action == ActionPass {
		err := fn()
		w.record(op, attemptID, instID, fenceSeq, ActionPass, err)
		return err
	}
	switch rule.Action {
	case ActionDrop:
		// Silently drops dispatch without invoking Inner (simulating lost wire command).
		w.record(op, attemptID, instID, fenceSeq, ActionDrop, nil)
		return nil
	case ActionDelay:
		if rule.Delay > 0 {
			w.Clock.Advance(rule.Delay)
		}
		err := fn()
		w.record(op, attemptID, instID, fenceSeq, ActionDelay, err)
		return err
	case ActionDuplicate:
		firstErr := fn()
		secondErr := fn()
		err := firstErr
		if err == nil {
			err = secondErr
		}
		w.record(op, attemptID, instID, fenceSeq, ActionDuplicate, err)
		return err
	case ActionError:
		err := rule.Err
		if err == nil {
			err = errors.New("faulty: injected error")
		}
		w.record(op, attemptID, instID, fenceSeq, ActionError, err)
		return err
	default:
		err := fn()
		w.record(op, attemptID, instID, fenceSeq, ActionPass, err)
		return err
	}
}

// EnqueueNodeResult intercepts an async node_result event and applies drop/duplicate/reorder rules.
func (w *Wrapper) EnqueueNodeResult(ev NodeResultEvent) {
	rule, ok := w.matchRule(OpNodeResult)
	if !ok || rule.Action == ActionPass {
		w.mu.Lock()
		w.pendingResult = append(w.pendingResult, ev)
		w.mu.Unlock()
		w.record(OpNodeResult, ev.AttemptID, "", ev.FenceSeq, ActionPass, ev.Err)
		return
	}
	switch rule.Action {
	case ActionDrop:
		w.record(OpNodeResult, ev.AttemptID, "", ev.FenceSeq, ActionDrop, ev.Err)
	case ActionDuplicate:
		w.mu.Lock()
		w.pendingResult = append(w.pendingResult, ev, ev)
		w.mu.Unlock()
		w.record(OpNodeResult, ev.AttemptID, "", ev.FenceSeq, ActionDuplicate, ev.Err)
	case ActionReorder:
		w.mu.Lock()
		w.pendingResult = append([]NodeResultEvent{ev}, w.pendingResult...)
		w.mu.Unlock()
		w.record(OpNodeResult, ev.AttemptID, "", ev.FenceSeq, ActionReorder, ev.Err)
	case ActionDelay:
		if rule.Delay > 0 {
			w.Clock.Advance(rule.Delay)
		}
		w.mu.Lock()
		w.pendingResult = append(w.pendingResult, ev)
		w.mu.Unlock()
		w.record(OpNodeResult, ev.AttemptID, "", ev.FenceSeq, ActionDelay, ev.Err)
	default:
		w.mu.Lock()
		w.pendingResult = append(w.pendingResult, ev)
		w.mu.Unlock()
		w.record(OpNodeResult, ev.AttemptID, "", ev.FenceSeq, ActionPass, ev.Err)
	}
}

// ShufflePendingResults deterministically permutes queued node_result deliveries using the wrapper's seed.
func (w *Wrapper) ShufflePendingResults() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rng.Shuffle(len(w.pendingResult), func(i, j int) {
		w.pendingResult[i], w.pendingResult[j] = w.pendingResult[j], w.pendingResult[i]
	})
}

// FlushNodeResults delivers all queued node_result events to OnNodeResult in current queue order.
func (w *Wrapper) FlushNodeResults(ctx context.Context) error {
	w.mu.Lock()
	batch := w.pendingResult
	w.pendingResult = nil
	w.mu.Unlock()
	if w.OnNodeResult == nil {
		return nil
	}
	for _, ev := range batch {
		if err := w.OnNodeResult(ctx, ev); err != nil {
			return err
		}
	}
	return nil
}
