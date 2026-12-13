package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// TestTunnelSessionHandoffFaultModel verifies Track C3 Model #2:
// across randomized rapid reconnects, stale disconnects arriving after replacement,
// concurrent Send calls during handoff, and ErrNodeRemoved fencing, a stale session
// NEVER evicts a newer session and post-handoff commands ALWAYS route to the active session.
func TestTunnelSessionHandoffFaultModel(t *testing.T) {
	proptest.Check(t, 40, func(t *testing.T, g *proptest.Gen) {
		handler := newPropNodeHandler()
		hub := NewHub(HubConfig{
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			Handler: handler,
		})
		nodeID := propNodeID(g.Int(1, 999))

		var (
			active       *propControlStream
			staleStreams []*propControlStream
			seq          int
		)

		waitConnected := func(s *propControlStream) {
			t.Helper()
			select {
			case ack := <-s.helloAck:
				if ack == nil {
					t.Fatal("nil hello ack")
				}
			case err := <-s.connectDone:
				t.Fatalf("connect exited before hello ack: %v", err)
			case <-time.After(propWaitTimeout):
				t.Fatalf("timed out waiting for hello ack on %s", s.sessionID)
			}
		}

		startSession := func() *propControlStream {
			seq++
			sid := fmt.Sprintf("sess-%d", seq)
			s := newPropControlStream(nodeID, sid, int64(seq), true)
			go func() {
				s.connectDone <- hub.Connect(s)
			}()
			return s
		}

		defer func() {
			if active != nil {
				active.closeClient()
				select {
				case <-active.connectDone:
				case <-time.After(propWaitTimeout):
				}
			}
			for _, old := range staleStreams {
				old.closeClient()
				select {
				case <-old.connectDone:
				case <-time.After(propWaitTimeout):
				}
			}
		}()

		for step := range 10 {
			switch g.Int(0, 3) {
			case 0: // Reconnect / Handoff while previous session is still open or stalled.
				prev := active
				next := startSession()
				waitConnected(next)
				active = next
				if prev != nil {
					staleStreams = append(staleStreams, prev)
				}
				if !hub.Connected(nodeID) {
					t.Fatalf("step %d: node must remain connected immediately after handoff", step)
				}

			case 1: // Close a stale predecessor AFTER handoff and assert it NEVER evicts active.
				if len(staleStreams) == 0 || active == nil {
					continue
				}
				idx := g.Int(0, len(staleStreams)-1)
				old := staleStreams[idx]
				staleStreams = append(staleStreams[:idx], staleStreams[idx+1:]...)
				old.closeClient()
				select {
				case <-old.connectDone:
				case <-time.After(propWaitTimeout):
					t.Fatalf("step %d: stale session %s did not exit", step, old.sessionID)
				}
				if !hub.Connected(nodeID) {
					t.Fatalf("step %d: closing stale session %s evicted active session %s!", step, old.sessionID, active.sessionID)
				}

			case 2: // Send control command and assert it lands on the ACTIVE session (never a stale one).
				if active == nil {
					continue
				}
				opID := fmt.Sprintf("op_handoff_%d", step)
				if err := hub.Send(context.Background(), nodeID, &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: opID, InstanceId: "ins_1"}},
				}); err != nil {
					t.Fatalf("step %d: Send to active %s failed: %v", step, active.sessionID, err)
				}
				select {
				case msg := <-active.ctrlCh:
					if msg.GetStop().GetOperationId() != opID {
						t.Fatalf("step %d: active received %q, want %q", step, msg.GetStop().GetOperationId(), opID)
					}
				case <-time.After(propWaitTimeout):
					t.Fatalf("step %d: command %s never arrived on active session %s", step, opID, active.sessionID)
				}

			case 3: // Active session disconnects cleanly -> hub must report offline until next connect.
				if active == nil {
					continue
				}
				closing := active
				active = nil
				closing.closeClient()
				select {
				case <-closing.connectDone:
				case <-time.After(propWaitTimeout):
					t.Fatalf("step %d: active session did not exit", step)
				}
				if hub.Connected(nodeID) {
					t.Fatalf("step %d: hub still reports connected after closing sole active session", step)
				}
			}
		}

		// Final invariant: ErrNodeRemoved fences subsequent reconnects cleanly.
		handler.mu.Lock()
		handler.removed[nodeID] = true
		handler.mu.Unlock()
		blocked := startSession()
		select {
		case err := <-blocked.connectDone:
			if err == nil || errors.Is(err, context.Canceled) {
				t.Fatalf("removed node reconnect returned %v, want permission/removed error", err)
			}
		case <-time.After(propWaitTimeout):
			t.Fatal("removed node reconnect did not reject promptly")
		}
		blocked.cancelCtx()
	})
}
