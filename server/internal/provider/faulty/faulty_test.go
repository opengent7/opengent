package faulty

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
)

type stubProvider struct {
	ensures int
	stops   int
	deletes int
}

func (s *stubProvider) Ensure(context.Context, provider.EnsureRequest) error { s.ensures++; return nil }

func (s *stubProvider) Stop(context.Context, provider.StopRequest) error { s.stops++; return nil }

func (s *stubProvider) Delete(context.Context, provider.DeleteRequest) error { s.deletes++; return nil }

func (s *stubProvider) Dial(context.Context, provider.Instance, uint32) (net.Conn, error) {
	return nil, errors.New("unused")
}

func (s *stubProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Ephemeral: true}
}

func TestFaultyWrapperDropDuplicateDelayErrorAndReorder(t *testing.T) {
	inner := &stubProvider{}
	clk := NewFakeClock(time.Unix(1_800_000_000, 0))
	w := New(inner, clk, 42)
	ctx := context.Background()

	// 1. Drop Ensure
	w.AddRule(Rule{Op: OpEnsure, Action: ActionDrop, Remaining: 1})
	if err := w.Ensure(ctx, provider.EnsureRequest{AttemptID: "op_1.1", Instance: provider.Instance{ID: "ins_1"}, FenceSeq: 1}); err != nil {
		t.Fatal(err)
	}
	if inner.ensures != 0 {
		t.Fatalf("dropped Ensure invoked inner %d times", inner.ensures)
	}

	// 2. Duplicate Stop
	w.AddRule(Rule{Op: OpStop, Action: ActionDuplicate, Remaining: 1})
	if err := w.Stop(ctx, provider.StopRequest{AttemptID: "op_2.1", Instance: provider.Instance{ID: "ins_1"}, FenceSeq: 2}); err != nil {
		t.Fatal(err)
	}
	if inner.stops != 2 {
		t.Fatalf("duplicated Stop invoked inner %d times, want 2", inner.stops)
	}

	// 3. Delay Delete via fake clock (zero wall sleep)
	before := clk.Now()
	w.AddRule(Rule{Op: OpDelete, Action: ActionDelay, Delay: 30 * time.Second, Remaining: 1})
	if err := w.Delete(ctx, provider.DeleteRequest{AttemptID: "op_3.1", Instance: provider.Instance{ID: "ins_1"}, FenceSeq: 3}); err != nil {
		t.Fatal(err)
	}
	if clk.Now().Sub(before) != 30*time.Second || inner.deletes != 1 {
		t.Fatalf("delay delete: elapsed=%v deletes=%d", clk.Now().Sub(before), inner.deletes)
	}

	// 4. Injected ErrStaleStop
	w.AddRule(Rule{Op: OpStop, Action: ActionError, Err: provider.ErrStaleStop, Remaining: 1})
	if err := w.Stop(ctx, provider.StopRequest{AttemptID: "op_4.1", Instance: provider.Instance{ID: "ins_1"}, FenceSeq: 1}); !errors.Is(err, provider.ErrStaleStop) {
		t.Fatalf("expected ErrStaleStop, got %v", err)
	}

	// 5. Reorder async node_results
	var delivered []string
	w.OnNodeResult = func(_ context.Context, ev NodeResultEvent) error {
		delivered = append(delivered, ev.AttemptID)
		return nil
	}
	w.EnqueueNodeResult(NodeResultEvent{AttemptID: "op_a.1", FenceSeq: 1})
	w.AddRule(Rule{Op: OpNodeResult, Action: ActionReorder, Remaining: 1})
	w.EnqueueNodeResult(NodeResultEvent{AttemptID: "op_b.1", FenceSeq: 2})
	if err := w.FlushNodeResults(ctx); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 2 || delivered[0] != "op_b.1" || delivered[1] != "op_a.1" {
		t.Fatalf("reordered deliveries = %v, want [op_b.1 op_a.1]", delivered)
	}
	if len(w.Trace()) != 6 {
		t.Fatalf("expected 6 trace events, got %d", len(w.Trace()))
	}
}
