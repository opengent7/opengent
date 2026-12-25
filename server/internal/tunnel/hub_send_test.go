package tunnel

import (
	"context"
	"errors"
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
	h := NewHub(HubConfig{})
	s := &session{nodeID: "nod_sync", send: make(chan queuedControl, sendQueueDepth), done: make(chan struct{})}
	s.durableStopAck.Store(true)
	h.sessions["nod_sync"] = s

	precedingBlocked := make(chan struct{})
	releasePreceding := make(chan struct{})
	stopWrites := 0
	laterDelivered := make(chan string, 1)

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for q := range s.send {
			if q.msg.GetEnsure() != nil {
				if q.msg.GetEnsure().GetOperationId() == "op_block.1" {
					close(precedingBlocked)
					<-releasePreceding
					continue
				}
				laterDelivered <- q.msg.GetEnsure().GetOperationId()
				continue
			}
			if stop := q.msg.GetStop(); stop != nil && stop.GetRequireDurableStopAck() && !s.durableStopAck.Load() {
				if q.done != nil {
					q.done <- ErrExplicitRejection
				}
				continue
			}
			if q.msg.GetStop() != nil {
				stopWrites++
			}
			if q.done != nil {
				q.done <- nil
			}
		}
	}()

	if err := h.Send(context.Background(), "nod_sync", &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "op_block.1"}},
	}); err != nil {
		t.Fatalf("enqueue blocking ensure: %v", err)
	}
	<-precedingBlocked

	stopErrCh := make(chan error, 1)
	go func() {
		stopErrCh <- h.Send(context.Background(), "nod_sync", &tunnelv1.ControlMessage{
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
	close(releasePreceding)

	select {
	case err := <-stopErrCh:
		if !errors.Is(err, ErrExplicitRejection) {
			t.Fatalf("Hub.Send after pre-write downgrade = %v, want ErrExplicitRejection", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Hub.Send rejection")
	}
	if err := h.Send(context.Background(), "nod_sync", &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "op_later.1"}},
	}); err != nil {
		t.Fatalf("send later message: %v", err)
	}
	select {
	case got := <-laterDelivered:
		if got != "op_later.1" {
			t.Fatalf("later message = %q, want op_later.1", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("later message was not delivered")
	}
	close(s.send)
	<-writerDone
	if stopWrites != 0 {
		t.Fatalf("downgraded session must write 0 Stop frames to stream, got %d", stopWrites)
	}
}
