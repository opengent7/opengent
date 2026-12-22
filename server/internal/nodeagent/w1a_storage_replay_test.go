package nodeagent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type verifiableFakeProvider struct {
	*fakeProvider
	lastEnsureSpec docker.Spec
	absent         bool
	verifyErr      error
	verifyCalls    int
}

func (p *verifiableFakeProvider) Ensure(ctx context.Context, s docker.Spec) error {
	p.mu.Lock()
	p.lastEnsureSpec = s
	p.mu.Unlock()
	return p.fakeProvider.Ensure(ctx, s)
}

func (p *verifiableFakeProvider) VerifyStorageAbsent(context.Context, string) (bool, error) {
	p.mu.Lock()
	p.verifyCalls++
	absent, err := p.absent, p.verifyErr
	p.mu.Unlock()
	return absent, err
}

func TestHandleControlThreadsInPlaceIdentityRepairToDockerSpec(t *testing.T) {
	prov := &verifiableFakeProvider{fakeProvider: newFake(), absent: true}
	a := New(prov, "test", quiet)
	ch := make(chan *tunnelv1.AgentMessage, 8)
	a.SetSender(sink{ch: ch})

	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{
			Ensure: &tunnelv1.EnsureInstance{
				OperationId:           "op_01j9a000000000000000000001.1",
				InstanceId:            "ins_repair",
				TenantId:              "tnt_1",
				Image:                 "runtime:v1",
				InPlaceIdentityRepair: true,
			},
		},
	})
	a.Wait()

	if !prov.lastEnsureSpec.InPlaceIdentityRepair {
		t.Fatal("expected InPlaceIdentityRepair=true threaded to docker.Spec")
	}
}

func TestDeletePersistsAndReplaysStorageAbsentVerifiedAcrossDisconnect(t *testing.T) {
	stateDir := t.TempDir()
	prov := &verifiableFakeProvider{fakeProvider: newFake(), absent: true}
	prov.setState("ins_eph", docker.StateRunning)

	a := New(prov, "test", quiet)
	a.SetStateDir(stateDir)
	// Sender is nil to simulate disconnect when delete finishes.
	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Delete{
			Delete: &tunnelv1.DeleteInstance{
				OperationId: "op_01j9a000000000000000000010.1",
				InstanceId:  "ins_eph",
				KeepVolume:  false,
				FenceSeq:    42,
			},
		},
	})
	a.Wait()

	if prov.verifyCalls != 1 {
		t.Fatalf("VerifyStorageAbsent calls = %d, want 1", prov.verifyCalls)
	}

	restarted := New(prov, "test", quiet)
	restarted.SetStateDir(stateDir)
	ch := make(chan *tunnelv1.AgentMessage, 8)
	restarted.SetSender(sink{ch: ch})
	restarted.ReplayResults(context.Background(), true)

	select {
	case msg := <-ch:
		res := msg.GetResult()
		if res == nil {
			t.Fatalf("expected OperationResult replay, got %T", msg.GetPayload())
		}
		if res.GetOperationId() != "op_01j9a000000000000000000010.1" || !res.GetOk() || !res.GetStorageAbsentVerified() {
			t.Fatalf("replayed result lost StorageAbsentVerified: %+v", res)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for replayed delete result")
	}

	t.Run("KeepVolume=true does not claim StorageAbsentVerified", func(t *testing.T) {
		prov2 := &verifiableFakeProvider{fakeProvider: newFake(), absent: true}
		a2 := New(prov2, "test", quiet)
		ch2 := make(chan *tunnelv1.AgentMessage, 8)
		a2.SetSender(sink{ch: ch2})
		a2.HandleControl(context.Background(), &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{
				Delete: &tunnelv1.DeleteInstance{
					OperationId: "op_01j9a000000000000000000011.1",
					InstanceId:  "ins_keep",
					KeepVolume:  true,
				},
			},
		})
		a2.Wait()
		res := (<-ch2).GetResult()
		if res == nil || !res.GetOk() || res.GetStorageAbsentVerified() {
			t.Fatalf("keep_volume=true result = %+v", res)
		}
		if prov2.verifyCalls != 0 {
			t.Fatalf("keep_volume=true should not verify storage absent, calls=%d", prov2.verifyCalls)
		}
	})

	t.Run("failed storage absence verification fails delete with StorageAbsentVerified=false", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			absent bool
			err    error
		}{
			{"still present", false, nil},
			{"verify error", false, errors.New("docker inspect failed")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				prov3 := &verifiableFakeProvider{fakeProvider: newFake(), absent: tc.absent, verifyErr: tc.err}
				a3 := New(prov3, "test", quiet)
				ch3 := make(chan *tunnelv1.AgentMessage, 8)
				a3.SetSender(sink{ch: ch3})
				a3.HandleControl(context.Background(), &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_Delete{
						Delete: &tunnelv1.DeleteInstance{
							OperationId: "op_01j9a000000000000000000012.1",
							InstanceId:  "ins_fail",
							KeepVolume:  false,
						},
					},
				})
				a3.Wait()
				res := (<-ch3).GetResult()
				if res == nil || res.GetOk() || res.GetStorageAbsentVerified() {
					t.Fatalf("expected failed delete with StorageAbsentVerified=false, got %+v", res)
				}
			})
		}
	})
}
