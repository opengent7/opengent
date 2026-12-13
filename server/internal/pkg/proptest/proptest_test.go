package proptest

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestGeneratorsAndStateMachine(t *testing.T) {
	Check(t, 100, func(t *testing.T, g *Gen) {
		v := g.Int(-5, 10)
		if v < -5 || v > 10 {
			t.Fatalf("Int out of bounds: %d", v)
		}
		s := g.UTF8(0, 32)
		if !utf8.ValidString(s) {
			t.Fatalf("UTF8 produced invalid string: %q", s)
		}
		raw := g.Bytes(0, 64)
		chunks := g.ChunkSplit(raw, 1, 7)
		if !bytes.Equal(bytes.Join(chunks, nil), raw) {
			t.Fatal("ChunkSplit did not reconstruct original bytes")
		}
	})

	RunStateMachine(t, 40, 20, func(_ *Gen) Machine {
		return &counterMachine{}
	})
}

type counterMachine struct {
	n int
}

func (m *counterMachine) Step(g *Gen) Action {
	if g.Bool() || m.n == 0 {
		return Action{Name: "inc", Run: func(*testing.T) { m.n++ }}
	}
	return Action{Name: "dec", Run: func(*testing.T) { m.n-- }}
}

func (m *counterMachine) Check(t *testing.T) {
	if m.n < 0 {
		t.Fatalf("negative counter: %d", m.n)
	}
}

type fakeTB struct {
	name   string
	failed bool
	logs   []string
}

func (f *fakeTB) Helper()      {}
func (f *fakeTB) Name() string { return f.name }
func (f *fakeTB) Failed() bool { return f.failed }
func (f *fakeTB) Logf(format string, args ...any) {
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
}

func (f *fakeTB) Errorf(format string, args ...any) {
	f.failed = true
	f.Logf(format, args...)
}

func (f *fakeTB) FailNow() {
	f.failed = true
	runtime.Goexit()
}

func (f *fakeTB) Fatalf(format string, args ...any) {
	f.Errorf(format, args...)
	f.FailNow()
}

func (f *fakeTB) SkipNow() {
	runtime.Goexit()
}

func runIsolated(fn func()) (panicked any) {
	done := make(chan struct{})
	go func() {
		defer func() {
			if r := recover(); r != nil {
				panicked = r
			}
			close(done)
		}()
		fn()
	}()
	<-done
	return panicked
}

func mapEnv(m map[string]string) lookupEnvFunc {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestCheckLogsSeedOnFatalfAndStops(t *testing.T) {
	ftb := &fakeTB{name: "TestSampleFatalf"}
	calls := 0
	panicked := runIsolated(func() {
		runCheck(ftb, 10, false, mapEnv(nil), func(_ *Gen) {
			calls++
			if calls == 3 {
				ftb.Fatalf("boom at call 3")
			}
		})
	})
	if panicked != nil {
		t.Fatalf("unexpected panic: %v", panicked)
	}
	if !ftb.failed {
		t.Fatal("expected fakeTB to be marked failed")
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3 (should stop immediately on Fatalf)", calls)
	}
	joined := strings.Join(ftb.logs, "\n")
	if !strings.Contains(joined, "iteration 2") || !strings.Contains(joined, "PROPTEST_SEED=") {
		t.Fatalf("missing seed/iteration diagnostic in logs:\n%s", joined)
	}
}

func TestCheckLogsSeedOnceOnErrorfAndStops(t *testing.T) {
	ftb := &fakeTB{name: "TestSampleErrorf"}
	calls := 0
	_ = runIsolated(func() {
		runCheck(ftb, 10, false, mapEnv(nil), func(_ *Gen) {
			calls++
			if calls == 2 {
				ftb.Errorf("soft failure")
			}
		})
	})
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (should stop after first failed iteration)", calls)
	}
	diagCount := 0
	for _, line := range ftb.logs {
		if strings.Contains(line, "PROPTEST_SEED=") {
			diagCount++
		}
	}
	if diagCount != 1 {
		t.Fatalf("diagnostic count = %d, want 1; logs:\n%s", diagCount, strings.Join(ftb.logs, "\n"))
	}
}

func TestCheckDoesNotLogFailureOnSkip(t *testing.T) {
	ftb := &fakeTB{name: "TestSampleSkip"}
	_ = runIsolated(func() {
		runCheck(ftb, 5, false, mapEnv(nil), func(_ *Gen) {
			ftb.SkipNow()
		})
	})
	if ftb.failed {
		t.Fatal("skip must not mark fakeTB failed")
	}
	if len(ftb.logs) != 0 {
		t.Fatalf("expected no diagnostic logs on skip, got: %v", ftb.logs)
	}
}

func TestCheckLogsSeedAndRethrowsPanic(t *testing.T) {
	ftb := &fakeTB{name: "TestSamplePanic"}
	panicked := runIsolated(func() {
		runCheck(ftb, 5, false, mapEnv(nil), func(_ *Gen) {
			panic("unexpected invariant crash")
		})
	})
	if panicked != "unexpected invariant crash" {
		t.Fatalf("panicked = %v, want original panic value", panicked)
	}
	joined := strings.Join(ftb.logs, "\n")
	if !strings.Contains(joined, "panicked at iteration 0") || !strings.Contains(joined, "PROPTEST_SEED=") {
		t.Fatalf("missing panic seed diagnostic in logs:\n%s", joined)
	}
}

func TestCheckReproduceBySeedAndIter(t *testing.T) {
	// Capture iteration 4 output under normal run.
	var wantVal uint64
	ftbNormal := &fakeTB{name: "TestSampleRepro"}
	_ = runIsolated(func() {
		idx := 0
		runCheck(ftbNormal, 10, false, mapEnv(nil), func(g *Gen) {
			v := g.Uint64()
			if idx == 4 {
				wantVal = v
			}
			idx++
		})
	})

	// Reproducing by PROPTEST_ITER=4 must execute exactly once with identical generator output.
	var gotIterVal uint64
	iterCalls := 0
	ftbIter := &fakeTB{name: "TestSampleRepro"}
	_ = runIsolated(func() {
		runCheck(ftbIter, 10, false, mapEnv(map[string]string{"PROPTEST_ITER": "4"}), func(g *Gen) {
			iterCalls++
			gotIterVal = g.Uint64()
		})
	})
	if iterCalls != 1 || gotIterVal != wantVal {
		t.Fatalf("PROPTEST_ITER replay: calls=%d val=%#x, want calls=1 val=%#x", iterCalls, gotIterVal, wantVal)
	}

	// Reproducing by PROPTEST_SEED must execute exactly once with that exact seed.
	s1, s2 := seedFor("TestSampleRepro")
	seedEnv := fmt.Sprintf("%#x,%#x", iterSeed1(s1, 4), iterSeed2(s2, 4))
	var gotSeedVal uint64
	seedCalls := 0
	ftbSeed := &fakeTB{name: "TestSampleRepro"}
	_ = runIsolated(func() {
		runCheck(ftbSeed, 10, false, mapEnv(map[string]string{"PROPTEST_SEED": seedEnv}), func(g *Gen) {
			seedCalls++
			gotSeedVal = g.Uint64()
		})
	})
	if seedCalls != 1 || gotSeedVal != wantVal {
		t.Fatalf("PROPTEST_SEED replay: calls=%d val=%#x, want calls=1 val=%#x", seedCalls, gotSeedVal, wantVal)
	}
}

type stubMachine struct {
	stepNum int
}

func (m *stubMachine) Step(_ *Gen) Action {
	m.stepNum++
	return Action{Name: fmt.Sprintf("op_%d", m.stepNum)}
}

func (m *stubMachine) Check(_ *testing.T) {}

func TestRunStateMachineLogsTraceOnFatalfInActionAndCheck(t *testing.T) {
	for _, failStage := range []string{"action", "check"} {
		t.Run(failStage, func(t *testing.T) {
			ftb := &fakeTB{name: "TestSM_" + failStage}
			_ = runIsolated(func() {
				runStateMachine(
					ftb, 5, 6, false, mapEnv(nil),
					func(_ *Gen) Machine { return &stubMachine{} },
					func(act Action) {
						if failStage == "action" && act.Name == "op_2" {
							ftb.Fatalf("action boom")
						}
					},
					func(m Machine) {
						if failStage == "check" && m.(*stubMachine).stepNum == 2 {
							ftb.Fatalf("invariant boom")
						}
					},
				)
			})
			if !ftb.failed {
				t.Fatalf("%s: expected failure", failStage)
			}
			joined := strings.Join(ftb.logs, "\n")
			if !strings.Contains(joined, "during "+failStage) {
				t.Fatalf("%s: missing stage in logs:\n%s", failStage, joined)
			}
			if !strings.Contains(joined, "0:op_1 -> 1:op_2") || !strings.Contains(joined, "PROPTEST_SEED=") {
				t.Fatalf("%s: missing trace or seed in logs:\n%s", failStage, joined)
			}
		})
	}
}
