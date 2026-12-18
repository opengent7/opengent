package sandbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func TestAttemptGateConcurrentProperties(t *testing.T) {
	t.Parallel()

	proptest.Check(t, 60, func(t *testing.T, g *proptest.Gen) {
		var gate AttemptGate

		keyCount := g.Int(3, 7)
		keys := make([]string, keyCount)
		for i := range keys {
			keys[i] = fmt.Sprintf("op_%d.%d", i, g.Int(1, 3))
		}

		panicKey := ""
		if g.Bool() {
			panicKey = proptest.OneOf(g, keys...)
		}
		keyErr := make(map[string]error, keyCount)
		for _, k := range keys {
			if k != panicKey && g.Bool() {
				keyErr[k] = fmt.Errorf("err-%s", k)
			}
		}

		var (
			execMu        sync.Mutex
			execCount     = map[string]int{}
			panickedOnce  = map[string]bool{}
			emptyExecs    atomic.Int32
			expectedEmpty int32
		)

		nCallers := g.Int(16, 36)
		type job struct {
			key string
		}
		jobs := make([]job, 0, nCallers)
		for range nCallers {
			if g.Int(0, 9) == 0 {
				jobs = append(jobs, job{key: ""})
				expectedEmpty++
				continue
			}
			k := proptest.OneOf(g, keys...)
			jobs = append(jobs, job{key: k})
		}

		leaderKey := ""
		for _, k := range keys {
			if k != panicKey {
				leaderKey = k
				break
			}
		}
		leaderEntered := make(chan struct{})
		leaderRelease := make(chan struct{})
		var leaderEnteredOnce sync.Once
		var leaderErr atomic.Pointer[error]

		var leaderWG sync.WaitGroup
		if leaderKey != "" {
			leaderWG.Add(1)
			go func() {
				defer leaderWG.Done()
				err := gate.Do(context.Background(), leaderKey, func() error {
					execMu.Lock()
					execCount[leaderKey]++
					execMu.Unlock()
					leaderEnteredOnce.Do(func() { close(leaderEntered) })
					<-leaderRelease
					return keyErr[leaderKey]
				})
				leaderErr.Store(&err)
			}()
			<-leaderEntered

			nCancelWaiters := g.Int(1, 3)
			var cancelWG sync.WaitGroup
			for range nCancelWaiters {
				cancelWG.Add(1)
				go func() {
					defer cancelWG.Done()
					cctx, cancel := context.WithCancel(context.Background())
					cancel()
					err := gate.Do(cctx, leaderKey, func() error {
						execMu.Lock()
						execCount[leaderKey]++
						execMu.Unlock()
						return nil
					})
					if !errors.Is(err, context.Canceled) {
						t.Errorf("canceled waiter on %s got %v, want context.Canceled", leaderKey, err)
					}
				}()
			}
			cancelWG.Wait()
		}

		var wg sync.WaitGroup
		releaseAt := len(jobs) / 2
		released := false
		releaseLeader := func() {
			if leaderKey != "" && !released {
				released = true
				close(leaderRelease)
			}
		}

		for idx, jb := range jobs {
			if idx == releaseAt {
				releaseLeader()
			}
			wg.Add(1)
			go func(j job) {
				defer wg.Done()
				var (
					gotErr   error
					didPanic bool
				)
				func() {
					defer func() {
						if recover() != nil {
							didPanic = true
						}
					}()
					gotErr = gate.Do(context.Background(), j.key, func() error {
						if j.key == "" {
							emptyExecs.Add(1)
							return nil
						}
						execMu.Lock()
						execCount[j.key]++
						shouldPanic := j.key == panicKey && !panickedOnce[j.key]
						if shouldPanic {
							panickedOnce[j.key] = true
						}
						execMu.Unlock()
						if shouldPanic {
							panic("injected attempt panic")
						}
						return keyErr[j.key]
					})
				}()

				if j.key == "" {
					if didPanic || gotErr != nil {
						t.Errorf("empty key unexpected panic=%v err=%v", didPanic, gotErr)
					}
					return
				}
				if j.key == panicKey {
					return
				}
				if didPanic {
					t.Errorf("non-panicking key %s panicked unexpectedly", j.key)
					return
				}
				want := keyErr[j.key]
				if (want == nil) != (gotErr == nil) || (want != nil && gotErr.Error() != want.Error()) {
					t.Errorf("key %s got err=%v, want %v", j.key, gotErr, want)
				}
			}(jb)
		}
		releaseLeader()
		leaderWG.Wait()
		wg.Wait()

		if leaderKey != "" {
			gotPtr := leaderErr.Load()
			if gotPtr == nil {
				t.Fatalf("leader on %s did not finish", leaderKey)
			}
			want := keyErr[leaderKey]
			got := *gotPtr
			if (want == nil) != (got == nil) || (want != nil && got.Error() != want.Error()) {
				t.Fatalf("leader on %s got err=%v, want %v", leaderKey, got, want)
			}
		}

		if got := emptyExecs.Load(); got != expectedEmpty {
			t.Fatalf("empty key executions = %d, want %d", got, expectedEmpty)
		}

		execMu.Lock()
		for _, k := range keys {
			if k == panicKey {
				continue
			}
			if execCount[k] > 1 {
				execMu.Unlock()
				t.Fatalf("key %s executed %d times (want <= 1)", k, execCount[k])
			}
		}
		execMu.Unlock()

		gate.mu.Lock()
		if len(gate.inFlight) != 0 {
			gate.mu.Unlock()
			t.Fatalf("inFlight leaked %d entries", len(gate.inFlight))
		}
		if len(gate.completed) != len(gate.completedOrder) || len(gate.completed) > maxTrackedAttempts {
			gate.mu.Unlock()
			t.Fatalf("completed coherence violated: completed=%d order=%d cap=%d",
				len(gate.completed), len(gate.completedOrder), maxTrackedAttempts)
		}
		gate.mu.Unlock()

		if panicKey != "" {
			var retryRan atomic.Bool
			err := gate.Do(context.Background(), panicKey, func() error {
				retryRan.Store(true)
				return nil
			})
			if err != nil {
				t.Fatalf("follow-up Do on panicKey %s failed: %v", panicKey, err)
			}
			gate.mu.Lock()
			_, cached := gate.completed[panicKey]
			inFlightLen := len(gate.inFlight)
			gate.mu.Unlock()
			if !cached || inFlightLen != 0 {
				t.Fatalf("after recovery Do on %s: cached=%v inFlight=%d (retryRan=%v)", panicKey, cached, inFlightLen, retryRan.Load())
			}
		}

		panicOnly := "panic-only-key"
		var sawPanic bool
		func() {
			defer func() {
				if recover() != nil {
					sawPanic = true
				}
			}()
			_ = gate.Do(context.Background(), panicOnly, func() error {
				panic("boom")
			})
		}()
		if !sawPanic {
			t.Fatal("expected panic to propagate from AttemptGate.Do")
		}
		gate.mu.Lock()
		_, poisonedInFlight := gate.inFlight[panicOnly]
		_, poisonedCompleted := gate.completed[panicOnly]
		compLen, orderLen := len(gate.completed), len(gate.completedOrder)
		gate.mu.Unlock()
		if poisonedInFlight || poisonedCompleted {
			t.Fatalf("panicking key poisoned gate: inFlight=%v completed=%v", poisonedInFlight, poisonedCompleted)
		}
		if compLen != orderLen || compLen > maxTrackedAttempts {
			t.Fatalf("completed=%d order=%d cap=%d", compLen, orderLen, maxTrackedAttempts)
		}
	})
}

func TestAttemptGateFIFOCapEvictionProp(t *testing.T) {
	t.Parallel()

	proptest.Check(t, 5, func(t *testing.T, g *proptest.Gen) {
		var gate AttemptGate

		extra := g.Int(16, 256)
		total := maxTrackedAttempts + extra
		execs := make([]int, total)

		for i := range total {
			key := fmt.Sprintf("k-%d", i)
			wantErr := error(nil)
			if i%7 == 0 {
				wantErr = fmt.Errorf("fail-%d", i)
			}
			err := gate.Do(context.Background(), key, func() error {
				execs[i]++
				return wantErr
			})
			if (wantErr == nil) != (err == nil) || (wantErr != nil && err.Error() != wantErr.Error()) {
				t.Fatalf("key %s err=%v want=%v", key, err, wantErr)
			}

			if i > 0 && i%128 == 0 {
				recentIdx := g.Int(max(0, i-maxTrackedAttempts+1), i)
				recentKey := fmt.Sprintf("k-%d", recentIdx)
				before := execs[recentIdx]
				_ = gate.Do(context.Background(), recentKey, func() error {
					execs[recentIdx]++
					return nil
				})
				if execs[recentIdx] != before {
					t.Fatalf("in-window key %s re-executed (step %d): before=%d after=%d", recentKey, i, before, execs[recentIdx])
				}
			}

			if i%512 == 0 {
				func() {
					defer func() { _ = recover() }()
					_ = gate.Do(context.Background(), fmt.Sprintf("panic-%d", i), func() error {
						panic("transient panic")
					})
				}()
			}
		}

		gate.mu.Lock()
		if len(gate.inFlight) != 0 {
			gate.mu.Unlock()
			t.Fatalf("inFlight = %d, want 0", len(gate.inFlight))
		}
		if len(gate.completed) != maxTrackedAttempts {
			gate.mu.Unlock()
			t.Fatalf("len(completed) = %d, want %d", len(gate.completed), maxTrackedAttempts)
		}
		if len(gate.completedOrder) != len(gate.completed) {
			gate.mu.Unlock()
			t.Fatalf("len(completedOrder) = %d != len(completed) = %d", len(gate.completedOrder), len(gate.completed))
		}
		seen := make(map[string]struct{}, len(gate.completedOrder))
		for idx, k := range gate.completedOrder {
			if _, dup := seen[k]; dup {
				gate.mu.Unlock()
				t.Fatalf("duplicate key %q in completedOrder", k)
			}
			seen[k] = struct{}{}
			if _, ok := gate.completed[k]; !ok {
				gate.mu.Unlock()
				t.Fatalf("completedOrder[%d]=%q missing from completed map", idx, k)
			}
			wantKey := fmt.Sprintf("k-%d", extra+idx)
			if k != wantKey {
				gate.mu.Unlock()
				t.Fatalf("FIFO order drift at %d: got %q, want %q", idx, k, wantKey)
			}
		}
		gate.mu.Unlock()

		for range 16 {
			survIdx := g.Int(extra, total-1)
			survKey := fmt.Sprintf("k-%d", survIdx)
			before := execs[survIdx]
			_ = gate.Do(context.Background(), survKey, func() error {
				execs[survIdx]++
				return nil
			})
			if execs[survIdx] != before {
				t.Fatalf("surviving key %s re-executed after FIFO fill", survKey)
			}
		}
	})
}
