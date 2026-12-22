package oginit

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"sync"
)

const BootRunPrefix = "boot:"

var bootRandReader = rand.Reader

func ResolveRunOpID(runOpID string) (string, error) {
	if runOpID != "" {
		return runOpID, nil
	}
	var b [16]byte
	if _, err := io.ReadFull(bootRandReader, b[:]); err != nil {
		return "", fmt.Errorf("generate boot run_op_id: %w", err)
	}
	return BootRunPrefix + hex.EncodeToString(b[:]), nil
}

type DrainTracker struct {
	mu            sync.Mutex
	runOpID       string
	holders       map[string]struct{}
	unconditional bool
}

func (t *DrainTracker) ResetForRun(runOpID string) {
	t.mu.Lock()
	t.runOpID = runOpID
	t.holders = nil
	t.unconditional = false
	t.mu.Unlock()
}

func (t *DrainTracker) StartRun(runOpID string) (string, error) {
	resolved, err := ResolveRunOpID(runOpID)
	if err != nil {
		return "", err
	}
	t.ResetForRun(resolved)
	return resolved, nil
}

func (t *DrainTracker) RunOpID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.runOpID
}

func (t *DrainTracker) IsHeld() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.unconditional || len(t.holders) > 0
}

func (t *DrainTracker) Handle(cmd DrainCommand, runtimeRunning bool) Response {
	if len(cmd.Holder) > 128 || len(cmd.RunOpID) > 128 {
		return Response{Error: "invalid drain parameter"}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch cmd.Action {
	case DrainAcquire:
		if cmd.RunOpID != "" && t.runOpID != cmd.RunOpID {
			return Response{OK: true, Stale: true, Drain: &DrainState{RuntimeRunning: runtimeRunning, RunOpID: t.runOpID}}
		}
		if !runtimeRunning {
			return Response{OK: true, Drain: &DrainState{RuntimeRunning: false, RunOpID: t.runOpID}}
		}
		alreadyHeld := false
		if cmd.Holder == "" {
			alreadyHeld = t.unconditional
			t.unconditional = true
		} else {
			if t.holders == nil {
				t.holders = map[string]struct{}{}
			}
			_, alreadyHeld = t.holders[cmd.Holder]
			t.holders[cmd.Holder] = struct{}{}
		}
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: true, RunOpID: t.runOpID, AlreadyHeld: alreadyHeld}}
	case DrainRollback:
		if cmd.Holder != "" && (cmd.RunOpID == "" || t.runOpID == cmd.RunOpID) {
			delete(t.holders, cmd.Holder)
		}
		stillHeld := t.unconditional || len(t.holders) > 0
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: runtimeRunning, StillHeld: stillHeld, RunOpID: t.runOpID}}
	case DrainPrepareRelease:
		if !runtimeRunning {
			t.releaseLocked(cmd.Holder)
			return Response{OK: true, Drain: &DrainState{RuntimeRunning: false, RunOpID: t.runOpID}}
		}
		if cmd.RunOpID != "" {
			if t.runOpID == "" {
				return Response{Error: "runtime drain run_op_id is unknown while runtime is running"}
			}
			if t.runOpID != cmd.RunOpID {
				return Response{OK: true, Stale: true, Drain: &DrainState{RuntimeRunning: true, RunOpID: t.runOpID}}
			}
		}
		stillHeld := false
		if cmd.Holder != "" {
			otherCount := len(t.holders)
			if _, ok := t.holders[cmd.Holder]; ok {
				otherCount--
			}
			stillHeld = t.unconditional || otherCount > 0
			if stillHeld {
				delete(t.holders, cmd.Holder)
			}
		}
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: true, StillHeld: stillHeld, RunOpID: t.runOpID}}
	case DrainCommitRelease:
		if cmd.RunOpID == "" || t.runOpID == cmd.RunOpID {
			t.releaseLocked(cmd.Holder)
		}
		stillHeld := t.unconditional || len(t.holders) > 0
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: runtimeRunning, StillHeld: stillHeld, RunOpID: t.runOpID}}
	default:
		return Response{Error: "unknown drain action"}
	}
}

func (t *DrainTracker) releaseLocked(holder string) {
	if holder == "" {
		t.holders = nil
		t.unconditional = false
		return
	}
	delete(t.holders, holder)
}
