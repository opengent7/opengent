package tunnel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestSendToEndedSessionReportsOffline(t *testing.T) {
	h := NewHub(HubConfig{})
	s := &session{nodeID: "nod_a", send: make(chan queuedControl, sendQueueDepth), done: make(chan struct{})}
	close(s.done)
	h.sessions["nod_a"] = s
	for range 200 {
		err := h.Send(context.Background(), "nod_a", &tunnelv1.ControlMessage{})
		if !errors.Is(err, ErrNodeOffline) {
			t.Fatalf("Send = %v, want ErrNodeOffline", err)
		}
	}
	if len(s.send) != 0 {
		t.Fatalf("%d messages were queued on the ended session", len(s.send))
	}
}

func TestHubRequiresCurrentSessionCapabilitiesForProtectedEnsure(t *testing.T) {
	allow := true
	msg := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_protected", InstanceId: "ins_a", AllowCreateData: &allow,
	}}}
	h := NewHub(HubConfig{})
	s := &session{nodeID: "nod_a", send: make(chan queuedControl, 1), done: make(chan struct{})}
	h.sessions[s.nodeID] = s
	if err := h.Send(context.Background(), s.nodeID, msg); !errors.Is(err, ErrDataProtectionRequired) {
		t.Fatalf("legacy session send error = %v, want ErrDataProtectionRequired", err)
	}
	if len(s.send) != 0 {
		t.Fatal("protected Ensure reached a session without data_protection")
	}
	s.dataProtection.Store(true)
	if err := h.Send(context.Background(), s.nodeID, msg); err != nil {
		t.Fatalf("data-protected session send: %v", err)
	}
	if len(s.send) != 1 {
		t.Fatal("protected Ensure did not reach its capable session")
	}
}

func TestHubRequiresInPlaceIdentityRepairCapability(t *testing.T) {
	h := NewHub(HubConfig{})
	s := &session{nodeID: "nod_a", send: make(chan queuedControl, 1), done: make(chan struct{})}
	h.sessions[s.nodeID] = s
	msg := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_repair", InstanceId: "ins_a", InPlaceIdentityRepair: true,
	}}}
	if err := h.Send(context.Background(), s.nodeID, msg); !errors.Is(err, ErrDataProtectionRequired) {
		t.Fatalf("legacy session send error = %v, want ErrDataProtectionRequired", err)
	}
	s.dataProtection.Store(true)
	if err := h.Send(context.Background(), s.nodeID, msg); !errors.Is(err, ErrDataProtectionRequired) {
		t.Fatalf("session without in_place_identity_repair = %v, want ErrDataProtectionRequired", err)
	}
	s.inPlaceIdentityRepair.Store(true)
	if err := h.Send(context.Background(), s.nodeID, msg); err != nil {
		t.Fatalf("identity-repair-capable session send: %v", err)
	}
}

func TestHubSendSyncRejectsDowngradedSessionBeforeStreamWrite(t *testing.T) {
	nodeID := propNodeID(99)
	handler := newPropNodeHandler()
	h := NewHub(HubConfig{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		Handler:           handler,
		HeartbeatInterval: time.Second,
	})
	cs := newPropControlStream(nodeID, "S1", 1, true)
	go func() { cs.connectDone <- h.Connect(cs) }()
	select {
	case <-cs.helloAck:
	case err := <-cs.connectDone:
		t.Fatalf("Hub.Connect failed before HelloAck: %v", err)
	case <-time.After(propWaitTimeout):
		t.Fatal("HelloAck timeout")
	}
	defer func() {
		cs.closeClient()
		_ = cs.waitConnectDone(t, "S1 close")
		cs.cancelCtx()
	}()

	h.mu.RLock()
	s := h.sessions[nodeID]
	h.mu.RUnlock()
	if s == nil {
		t.Fatalf("expected active session for %s", nodeID)
	}

	held := cs.armHoldSend()
	if err := h.Send(context.Background(), nodeID, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "op_block.1"}},
	}); err != nil {
		t.Fatalf("enqueue blocking ensure: %v", err)
	}
	select {
	case <-held:
	case <-time.After(propWaitTimeout):
		t.Fatal("timed out waiting for preceding Ensure to block stream.Send")
	}

	stopErrCh := make(chan error, 1)
	go func() {
		stopErrCh <- h.Send(context.Background(), nodeID, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
				OperationId: "op_auto.1", InstanceId: "ins_1", RequireDurableStopAck: true,
			}},
		})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for len(s.send) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for Stop to enqueue")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case err := <-stopErrCh:
		t.Fatalf("Hub.Send(require_durable_stop_ack=true) returned prematurely before stream write: %v", err)
	default:
	}

	s.durableStopAck.Store(false)
	cs.sendMu.Lock()
	gate := cs.holdSend
	cs.holdSend = nil
	cs.sendMu.Unlock()
	if gate != nil {
		close(gate)
	}

	select {
	case err := <-stopErrCh:
		if !errors.Is(err, ErrExplicitRejection) || !errors.Is(err, ErrDurableStopAckRequired) {
			t.Fatalf("Hub.Send after pre-write downgrade = %v, want ErrExplicitRejection+ErrDurableStopAckRequired", err)
		}
	case <-time.After(propWaitTimeout):
		t.Fatal("timed out waiting for Hub.Send rejection")
	}

	if err := h.Send(context.Background(), nodeID, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "op_later.1"}},
	}); err != nil {
		t.Fatalf("send later message: %v", err)
	}

	seenBlock := false
	seenLater := false
	for !seenLater {
		select {
		case msg := <-cs.ctrlCh:
			if msg.GetStop() != nil {
				t.Fatalf("downgraded session must write 0 Stop frames to stream, got %+v", msg.GetStop())
			}
			switch msg.GetEnsure().GetOperationId() {
			case "op_block.1":
				seenBlock = true
			case "op_later.1":
				seenLater = true
			}
		case <-time.After(propWaitTimeout):
			t.Fatal("later message was not delivered")
		}
	}
	if !seenBlock {
		t.Fatal("expected blocking ensure frame to be observed before later ensure")
	}
}
