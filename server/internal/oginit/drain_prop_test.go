package oginit

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

type drainRefModel struct {
	runOpID       string
	holders       map[string]struct{}
	unconditional bool
}

func newDrainRefModel() *drainRefModel {
	return &drainRefModel{holders: map[string]struct{}{}}
}

func (m *drainRefModel) resetForRun(runOpID string) {
	m.runOpID = runOpID
	m.holders = map[string]struct{}{}
	m.unconditional = false
}

func (m *drainRefModel) release(holder string) {
	if holder == "" {
		m.holders = map[string]struct{}{}
		m.unconditional = false
		return
	}
	delete(m.holders, holder)
}

func (m *drainRefModel) handle(cmd DrainCommand, runtimeRunning bool) Response {
	if len(cmd.Holder) > 128 || len(cmd.RunOpID) > 128 {
		return Response{Error: "invalid drain parameter"}
	}
	switch cmd.Action {
	case DrainAcquire:
		if cmd.RunOpID != "" && m.runOpID != cmd.RunOpID {
			return Response{OK: true, Stale: true, Drain: &DrainState{RuntimeRunning: runtimeRunning, RunOpID: m.runOpID}}
		}
		if !runtimeRunning {
			return Response{OK: true, Drain: &DrainState{RuntimeRunning: false, RunOpID: m.runOpID}}
		}
		var alreadyHeld bool
		if cmd.Holder == "" {
			alreadyHeld = m.unconditional
			m.unconditional = true
		} else {
			_, alreadyHeld = m.holders[cmd.Holder]
			m.holders[cmd.Holder] = struct{}{}
		}
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: true, RunOpID: m.runOpID, AlreadyHeld: alreadyHeld}}

	case DrainRollback:
		if cmd.Holder != "" && (cmd.RunOpID == "" || m.runOpID == cmd.RunOpID) {
			delete(m.holders, cmd.Holder)
		}
		stillHeld := m.unconditional || len(m.holders) > 0
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: runtimeRunning, StillHeld: stillHeld, RunOpID: m.runOpID}}

	case DrainPrepareRelease:
		if !runtimeRunning {
			m.release(cmd.Holder)
			return Response{OK: true, Drain: &DrainState{RuntimeRunning: false, RunOpID: m.runOpID}}
		}
		if cmd.RunOpID != "" {
			if m.runOpID == "" {
				return Response{Error: "runtime drain run_op_id is unknown while runtime is running"}
			}
			if m.runOpID != cmd.RunOpID {
				return Response{OK: true, Stale: true, Drain: &DrainState{RuntimeRunning: true, RunOpID: m.runOpID}}
			}
		}
		stillHeld := false
		if cmd.Holder != "" {
			other := len(m.holders)
			if _, ok := m.holders[cmd.Holder]; ok {
				other--
			}
			stillHeld = m.unconditional || other > 0
			if stillHeld {
				delete(m.holders, cmd.Holder)
			}
		}
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: true, StillHeld: stillHeld, RunOpID: m.runOpID}}

	case DrainCommitRelease:
		if cmd.RunOpID == "" || m.runOpID == cmd.RunOpID {
			m.release(cmd.Holder)
		}
		stillHeld := m.unconditional || len(m.holders) > 0
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: runtimeRunning, StillHeld: stillHeld, RunOpID: m.runOpID}}

	default:
		return Response{Error: "unknown drain action"}
	}
}

type drainMachine struct {
	tracker   DrainTracker
	ref       *drainRefModel
	knownRuns []string
	nextRun   int
}

func newDrainMachine() *drainMachine {
	return &drainMachine{ref: newDrainRefModel()}
}

func (m *drainMachine) pickHolder(g *proptest.Gen) string {
	switch g.Int(0, 6) {
	case 0:
		return ""
	case 1:
		return strings.Repeat("x", g.Int(129, 180))
	default:
		return proptest.OneOf(g, "h1", "h2", "h3", "h4")
	}
}

func (m *drainMachine) pickRunOpID(g *proptest.Gen) string {
	switch g.Int(0, 5) {
	case 0:
		return ""
	case 1:
		return m.ref.runOpID
	case 2:
		if len(m.knownRuns) > 0 {
			return proptest.OneOf(g, m.knownRuns...)
		}
		return "op_unknown"
	case 3:
		return "op_stale_" + g.AlphaNum(2, 6)
	case 4:
		return strings.Repeat("r", g.Int(129, 180))
	default:
		return m.ref.runOpID
	}
}

func (m *drainMachine) Step(g *proptest.Gen) proptest.Action {
	switch g.Int(0, 9) {
	case 0:
		explicit := ""
		if g.Bool() {
			m.nextRun++
			explicit = fmt.Sprintf("op_run_%d", m.nextRun)
		}
		return proptest.Action{
			Name: fmt.Sprintf("StartRun(%q)", explicit),
			Run: func(t *testing.T) {
				got, err := m.tracker.StartRun(explicit)
				if err != nil {
					t.Fatalf("StartRun(%q) unexpected err: %v", explicit, err)
				}
				if explicit != "" && got != explicit {
					t.Fatalf("StartRun(%q) = %q, want %q", explicit, got, explicit)
				}
				if explicit == "" {
					if !strings.HasPrefix(got, BootRunPrefix) || len(got) != len(BootRunPrefix)+32 {
						t.Fatalf("StartRun(\"\") returned malformed boot id %q", got)
					}
					if _, herr := hex.DecodeString(strings.TrimPrefix(got, BootRunPrefix)); herr != nil {
						t.Fatalf("StartRun(\"\") non-hex suffix in %q: %v", got, herr)
					}
				}
				m.ref.resetForRun(got)
				m.knownRuns = append(m.knownRuns, got)
			},
		}

	case 1:
		var runID string
		if g.Bool() {
			m.nextRun++
			runID = fmt.Sprintf("op_reset_%d", m.nextRun)
		}
		return proptest.Action{
			Name: fmt.Sprintf("ResetForRun(%q)", runID),
			Run: func(*testing.T) {
				m.tracker.ResetForRun(runID)
				m.ref.resetForRun(runID)
				if runID != "" {
					m.knownRuns = append(m.knownRuns, runID)
				}
			},
		}

	default:
		action := proptest.OneOf(g,
			DrainAcquire,
			DrainRollback,
			DrainPrepareRelease,
			DrainCommitRelease,
			"invalid_action",
		)
		cmd := DrainCommand{
			Action:  action,
			Holder:  m.pickHolder(g),
			RunOpID: m.pickRunOpID(g),
		}
		runtimeRunning := g.Bool()
		return proptest.Action{
			Name: fmt.Sprintf("Handle(%s,holderLen=%d,runLen=%d,running=%v)", action, len(cmd.Holder), len(cmd.RunOpID), runtimeRunning),
			Run: func(t *testing.T) {
				got := m.tracker.Handle(cmd, runtimeRunning)
				want := m.ref.handle(cmd, runtimeRunning)
				assertDrainResponseEqual(t, got, want)
			},
		}
	}
}

func (m *drainMachine) Check(t *testing.T) {
	t.Helper()
	if got := m.tracker.RunOpID(); got != m.ref.runOpID {
		t.Fatalf("RunOpID drift: got %q, want %q", got, m.ref.runOpID)
	}
	m.tracker.mu.Lock()
	defer m.tracker.mu.Unlock()
	if m.tracker.unconditional != m.ref.unconditional {
		t.Fatalf("unconditional drift: got %v, want %v", m.tracker.unconditional, m.ref.unconditional)
	}
	gotHolders := m.tracker.holders
	if gotHolders == nil {
		gotHolders = map[string]struct{}{}
	}
	if !maps.Equal(gotHolders, m.ref.holders) {
		t.Fatalf("holders drift: got %v, want %v", gotHolders, m.ref.holders)
	}
}

func assertDrainResponseEqual(t *testing.T, got, want Response) {
	t.Helper()
	if got.OK != want.OK || got.Stale != want.Stale || (got.Error == "") != (want.Error == "") || got.Error != want.Error {
		t.Fatalf("Response mismatch: got %+v, want %+v", got, want)
	}
	if (got.Drain == nil) != (want.Drain == nil) {
		t.Fatalf("Response.Drain nil mismatch: got %+v, want %+v", got.Drain, want.Drain)
	}
	if got.Drain != nil && *got.Drain != *want.Drain {
		t.Fatalf("Response.Drain mismatch: got %+v, want %+v", *got.Drain, *want.Drain)
	}
}

func TestDrainTrackerStateMachineProp(t *testing.T) {
	t.Parallel()

	proptest.RunStateMachine(t, 150, 50, func(_ *proptest.Gen) proptest.Machine {
		return newDrainMachine()
	})
}

type shortRandReader struct {
	data []byte
	err  error
}

func (r *shortRandReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

// Not parallel: mutates package-level bootRandReader.
func TestResolveRunOpIDFailsClosedAndHolderLengthRejectedProp(t *testing.T) {
	orig := bootRandReader
	t.Cleanup(func() { bootRandReader = orig })

	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		// 1. Failing / short entropy reader must ALWAYS fail closed and NEVER return boot:0000...
		partial := g.Bytes(0, 15)
		injectedErr := proptest.OneOf(g, io.EOF, io.ErrUnexpectedEOF, errors.New("entropy unavailable"))
		bootRandReader = &shortRandReader{data: partial, err: injectedErr}

		got, err := ResolveRunOpID("")
		if err == nil {
			t.Fatalf("ResolveRunOpID(\"\") with %d entropy bytes succeeded: %q", len(partial), got)
		}
		if got != "" {
			t.Fatalf("ResolveRunOpID(\"\") returned non-empty ID %q on error %v", got, err)
		}
		if strings.Contains(got, BootRunPrefix+"0000") {
			t.Fatalf("ResolveRunOpID leaked all-zero fallback %q", got)
		}

		// Explicit non-empty runOpID bypasses entropy reader and always succeeds.
		explicit := g.AlphaNum(1, 64)
		gotExplicit, err := ResolveRunOpID(explicit)
		if err != nil || gotExplicit != explicit {
			t.Fatalf("ResolveRunOpID(%q) = (%q, %v), want (%q, nil)", explicit, gotExplicit, err, explicit)
		}

		// Valid 16-byte entropy yields BootRunPrefix + 32 lowercase hex chars.
		entropy := g.Bytes(16, 16)
		bootRandReader = bytes.NewReader(entropy)
		gotValid, err := ResolveRunOpID("")
		wantValid := BootRunPrefix + hex.EncodeToString(entropy)
		if err != nil || gotValid != wantValid {
			t.Fatalf("ResolveRunOpID(\"\") with 16B entropy = (%q, %v), want (%q, nil)", gotValid, err, wantValid)
		}

		// 2. Oversized holder or run_op_id (> 128 bytes, ASCII or multibyte UTF-8)
		// must ALWAYS be rejected without mutating DrainTracker state.
		var tr DrainTracker
		tr.ResetForRun("op_stable")
		_ = tr.Handle(DrainCommand{Action: DrainAcquire, Holder: "h_valid", RunOpID: "op_stable"}, true)

		longStr := strings.Repeat("a", g.Int(129, 300))
		if g.Bool() {
			// Multibyte UTF-8 string with byte length > 128 even when rune count < 128.
			longStr = strings.Repeat("境", g.Int(43, 80))
		}
		action := proptest.OneOf(g, DrainAcquire, DrainRollback, DrainPrepareRelease, DrainCommitRelease)
		cmd := DrainCommand{Action: action}
		if g.Bool() {
			cmd.Holder = longStr
			cmd.RunOpID = "op_stable"
		} else {
			cmd.Holder = "h_valid"
			cmd.RunOpID = longStr
		}
		resp := tr.Handle(cmd, g.Bool())
		if resp.OK || resp.Error == "" {
			t.Fatalf("oversized drain param (holder=%dB run=%dB) was accepted: %+v", len(cmd.Holder), len(cmd.RunOpID), resp)
		}
		tr.mu.Lock()
		_, stillHasValid := tr.holders["h_valid"]
		holderCount := len(tr.holders)
		uncond := tr.unconditional
		tr.mu.Unlock()
		if !stillHasValid || holderCount != 1 || uncond {
			t.Fatalf("rejected oversized command mutated tracker: holders=%d hasValid=%v uncond=%v", holderCount, stillHasValid, uncond)
		}
	})
}
