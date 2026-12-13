package faulty

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// fencedSandbox simulates a stateful compute runtime guarded by monotonic FenceSeq
// and AttemptGate, verifying that dropped/duplicated/reordered Stop/Ensure calls and
// DrainTracker holder transitions never violate lifecycle safety invariants (Track C3 Model #1).
type fencedSandbox struct {
	mu           sync.Mutex
	running      bool
	highestFence uint64
	activeRunID  string
	gate         sandbox.AttemptGate
	stopCalls    int
	ensureCalls  int
}

func (s *fencedSandbox) Ensure(ctx context.Context, r provider.EnsureRequest) error {
	return s.gate.Do(ctx, "ensure:"+r.AttemptID, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.FenceSeq < s.highestFence {
			return provider.ErrStaleStop
		}
		s.highestFence = r.FenceSeq
		s.running = true
		s.activeRunID = r.AttemptID
		s.ensureCalls++
		return nil
	})
}

func (s *fencedSandbox) Stop(ctx context.Context, r provider.StopRequest) error {
	return s.gate.Do(ctx, "stop:"+r.AttemptID, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.FenceSeq < s.highestFence {
			return provider.ErrStaleStop
		}
		if r.AllowStop != nil {
			ok, err := r.AllowStop(ctx)
			if err != nil {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
			}
			if !ok {
				return provider.ErrStaleStop
			}
		}
		s.highestFence = r.FenceSeq
		s.running = false
		s.stopCalls++
		return nil
	})
}

func (s *fencedSandbox) Delete(context.Context, provider.DeleteRequest) error {
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
	return nil
}

func (*fencedSandbox) Dial(context.Context, provider.Instance, uint32) (net.Conn, error) {
	return nil, errors.New("unused")
}

func (*fencedSandbox) Capabilities() provider.Capabilities {
	return provider.Capabilities{Ephemeral: true}
}

func TestLifecycleDrainToStopFencingModel(t *testing.T) {
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		ctx := context.Background()
		sb := &fencedSandbox{}
		clk := NewFakeClock(time.Unix(1_800_000_000, 0))
		fw := New(sb, clk, g.Uint64())
		var drain oginit.DrainTracker

		// Reference state for differential checking.
		var (
			fenceSeq           uint64
			currentRun         string
			unackedStopPending bool
			refHolders         = map[string]bool{}
			refUncond          bool
			staleStops         []provider.StopRequest
		)

		holders := []string{"restart-op-1", "restart-op-2", "upgrade-op-3"}
		inst := provider.Instance{ID: "ins_fencing_model"}

		for step := range 25 {
			action := g.Int(0, 7)
			switch action {
			case 0: // Start / Ensure new run generation (only permitted if no unacked stop is pending).
				if unackedStopPending {
					continue
				}
				fenceSeq++
				runID := fmt.Sprintf("op_run_%d", fenceSeq)
				if _, err := drain.StartRun(runID); err != nil {
					t.Fatalf("step %d: StartRun: %v", step, err)
				}
				currentRun = runID
				clear(refHolders)
				refUncond = false
				if err := fw.Ensure(ctx, provider.EnsureRequest{
					AttemptID: runID + ".1", Instance: inst, FenceSeq: fenceSeq,
				}); err != nil {
					t.Fatalf("step %d: Ensure failed: %v", step, err)
				}

			case 1: // Acquire drain holder and verify AlreadyHeld differential invariant.
				h := holders[g.Int(0, len(holders)-1)]
				sb.mu.Lock()
				running := sb.running
				sb.mu.Unlock()
				resp := drain.Handle(oginit.DrainCommand{Action: oginit.DrainAcquire, Holder: h, RunOpID: currentRun}, running)
				if !resp.OK || resp.Drain == nil {
					t.Fatalf("step %d: DrainAcquire failed: %+v", step, resp)
				}
				if running {
					wantAlready := refHolders[h]
					if resp.Drain.AlreadyHeld != wantAlready {
						t.Fatalf("step %d: AlreadyHeld=%v want %v for holder %s", step, resp.Drain.AlreadyHeld, wantAlready, h)
					}
					refHolders[h] = true
				}

			case 2: // Rollback only a freshly acquired holder (never rollback when AlreadyHeld=true).
				h := holders[g.Int(0, len(holders)-1)]
				sb.mu.Lock()
				running := sb.running
				sb.mu.Unlock()
				resp := drain.Handle(oginit.DrainCommand{Action: oginit.DrainRollback, Holder: h, RunOpID: currentRun}, running)
				delete(refHolders, h)
				wantStillHeld := refUncond || len(refHolders) > 0
				if resp.Drain == nil || resp.Drain.StillHeld != wantStillHeld {
					t.Fatalf("step %d: DrainRollback StillHeld=%v want %v", step, resp.Drain, wantStillHeld)
				}

			case 3: // Dispatch Stop with injected fault (pass / duplicate / drop / ErrStopNotDispatched).
				if currentRun == "" {
					continue
				}
				stopFence := fenceSeq
				req := provider.StopRequest{
					AttemptID: fmt.Sprintf("op_stop_%d.%d", stopFence, step),
					Instance:  inst,
					FenceSeq:  stopFence,
					AllowStop: func(context.Context) (bool, error) {
						return stopFence == fenceSeq, nil
					},
				}
				staleStops = append(staleStops, req)
				faultKind := g.Int(0, 3)
				switch faultKind {
				case 0:
					// normal pass
				case 1:
					fw.AddRule(Rule{Op: OpStop, Action: ActionDuplicate, Remaining: 1})
				case 2:
					fw.AddRule(Rule{Op: OpStop, Action: ActionDrop, Remaining: 1})
					unackedStopPending = true
				case 3:
					fw.AddRule(Rule{Op: OpStop, Action: ActionError, Err: provider.ErrStopNotDispatched, Remaining: 1})
				}
				err := fw.Stop(ctx, req)
				if errors.Is(err, provider.ErrStopNotDispatched) {
					// Confirmed NOT dispatched: unacked stop is NOT created.
					if faultKind != 3 {
						t.Fatalf("step %d: unexpected ErrStopNotDispatched", step)
					}
				} else if err == nil && faultKind != 2 {
					unackedStopPending = false
					drain.ResetForRun("")
					currentRun = ""
					clear(refHolders)
					refUncond = false
				}

			case 4: // Replay a stale Stop from an older generation against a newer running generation!
				if len(staleStops) == 0 || currentRun == "" {
					continue
				}
				old := staleStops[g.Int(0, len(staleStops)-1)]
				if old.FenceSeq >= fenceSeq {
					continue
				}
				sb.mu.Lock()
				wasRunning := sb.running
				beforeRun := sb.activeRunID
				sb.mu.Unlock()
				// 1) Exact duplicate attempt ID must NEVER touch the newer generation (memoized or fenced).
				_ = fw.Stop(ctx, old)
				// 2) A late retry with a fresh attempt ID carrying the stale FenceSeq MUST return ErrStaleStop.
				late := old
				late.AttemptID = fmt.Sprintf("%s.late.%d", old.AttemptID, step)
				err := fw.Stop(ctx, late)
				if !errors.Is(err, provider.ErrStaleStop) {
					t.Fatalf("step %d: late stale Stop (fence %d < current %d) returned %v, want ErrStaleStop", step, late.FenceSeq, fenceSeq, err)
				}
				sb.mu.Lock()
				if sb.running != wasRunning || sb.activeRunID != beforeRun {
					sb.mu.Unlock()
					t.Fatalf("step %d: stale Stop mutated newer generation!", step)
				}
				sb.mu.Unlock()

			case 5: // Resolve pending dropped Stop via explicit fenced reconciliation.
				if !unackedStopPending {
					continue
				}
				fenceSeq++
				if err := fw.Stop(ctx, provider.StopRequest{
					AttemptID: fmt.Sprintf("op_reconcile_%d.1", fenceSeq),
					Instance:  inst,
					FenceSeq:  fenceSeq,
				}); err != nil {
					t.Fatalf("step %d: reconcile Stop failed: %v", step, err)
				}
				unackedStopPending = false
				drain.ResetForRun("")
				currentRun = ""
				clear(refHolders)
				refUncond = false

			case 6: // Stale DrainAcquire with wrong RunOpID must report Stale=true and never mutate holders.
				sb.mu.Lock()
				running := sb.running
				sb.mu.Unlock()
				resp := drain.Handle(oginit.DrainCommand{Action: oginit.DrainAcquire, Holder: "stale-holder", RunOpID: "op_ancient"}, running)
				if currentRun != "" && !resp.Stale {
					t.Fatalf("step %d: stale DrainAcquire must report Stale=true, got %+v", step, resp)
				}

			case 7: // Advance fake clock & shuffle queued node results.
				clk.Advance(time.Duration(g.Int(1, 30)) * time.Second)
				fw.EnqueueNodeResult(NodeResultEvent{AttemptID: fmt.Sprintf("op_%d.1", step), FenceSeq: fenceSeq})
				fw.ShufflePendingResults()
				_ = fw.FlushNodeResults(ctx)
			}
		}
	})
}
