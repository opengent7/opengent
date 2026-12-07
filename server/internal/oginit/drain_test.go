package oginit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type failingRandReader struct{ err error }

func (f failingRandReader) Read([]byte) (int, error) { return 0, f.err }

func TestStartRuntimeFailsClosedOnBootEntropyError(t *testing.T) {
	ctx := context.Background()
	rt := &fakeRuntime{}
	ag := &fakeAgent{}
	srv := &Server{Runtime: rt, Agent: ag, Logger: quiet}

	origBaseline := json.RawMessage(`{"nonce":"keep"}`)
	r1 := srv.Handle(ctx, Request{
		Op:                 OpStartRuntime,
		RunOpID:            "op_existing_1",
		Capabilities:       json.RawMessage(`{"revision":5,"skills":[]}`),
		CapabilityBaseline: origBaseline,
	})
	if !r1.OK || rt.starts != 1 {
		t.Fatalf("initial start failed: %+v starts=%d", r1, rt.starts)
	}
	acq := srv.Handle(ctx, Request{
		Op:    OpDrainState,
		Drain: &DrainCommand{Action: DrainAcquire, Holder: "h_keep", RunOpID: "op_existing_1"},
	})
	if !acq.OK || acq.Stale {
		t.Fatalf("acquire existing holder failed: %+v", acq)
	}

	origRand := bootRandReader
	bootRandReader = failingRandReader{err: errors.New("entropy exhausted")}
	t.Cleanup(func() { bootRandReader = origRand })
	beforeWrites := ag.fileWrites

	r2 := srv.Handle(ctx, Request{
		Op:                 OpStartRuntime,
		Files:              []File{{Path: ".codex/config.toml", Content: "x"}},
		Capabilities:       json.RawMessage(`{"revision":9,"skills":[]}`),
		CapabilityBaseline: json.RawMessage(`{"nonce":"overwrite"}`),
	})
	if r2.OK || !strings.Contains(r2.Error, "generate boot run_op_id") {
		t.Fatalf("expected OpStartRuntime to fail closed on entropy error, got %+v", r2)
	}
	if rt.starts != 1 || ag.fileWrites != beforeWrites || srv.latestRevision != 5 {
		t.Fatalf("failed start must not touch runtime/files/revision: starts=%d fileWrites=%d (want %d) rev=%d",
			rt.starts, ag.fileWrites, beforeWrites, srv.latestRevision)
	}
	st := srv.Handle(ctx, Request{Op: OpStatus})
	if !st.OK || st.Status == nil || st.Status.RunOpID != "op_existing_1" {
		t.Fatalf("failed start must preserve existing run_op_id: %+v", st)
	}
	baseResp := srv.Handle(ctx, Request{Op: OpCapabilityBaseline})
	if !baseResp.OK || string(baseResp.CapabilityBaseline) != string(origBaseline) {
		t.Fatalf("failed start must preserve existing capability baseline: %s", string(baseResp.CapabilityBaseline))
	}
	acq2 := srv.Handle(ctx, Request{
		Op:    OpDrainState,
		Drain: &DrainCommand{Action: DrainAcquire, Holder: "h_other", RunOpID: "op_existing_1"},
	})
	rel2 := srv.Handle(ctx, Request{
		Op:    OpDrainState,
		Drain: &DrainCommand{Action: DrainPrepareRelease, Holder: "h_other", RunOpID: "op_existing_1"},
	})
	if !acq2.OK || !rel2.OK || rel2.Drain == nil || !rel2.Drain.StillHeld {
		t.Fatalf("failed start must preserve existing drain holders: acq2=%+v rel2=%+v", acq2, rel2)
	}
}
