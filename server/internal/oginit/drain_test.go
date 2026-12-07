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

// TestStartRuntimeFailsClosedOnBootEntropyError 验证旧控制面省略 run_op_id 启动时，
// 若系统随机源失败则必须在改动任何运行/排空/修订状态前 fail closed，绝不生成全零 boot:* ID（D-126 P3 回归）。
func TestStartRuntimeFailsClosedOnBootEntropyError(t *testing.T) {
	ctx := context.Background()
	rt := &fakeRuntime{}
	ag := &fakeAgent{}
	srv := &Server{Runtime: rt, Agent: ag, Logger: quiet}

	// 1) 先以正常控制面启动并登记排空持有者与基线。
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

	// 2) 注入随机源故障，模拟旧控制面省略 run_op_id 发起 OpStartRuntime：
	// 必须立即返回错误，既不启动新 Runtime、不写入文件、不推进修订号，也完整保留既有 run_op_id、holder 与基线。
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
	// 既有排空持有者 h_keep 仍有效：加入并释放另一持有者后仍为 still_held=true。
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
