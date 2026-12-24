package operator

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type fakeScopedInstances struct {
	mu             sync.Mutex
	deletedTenant  string
	deletedProject string
	verifyResult   bool
	waitGoneCalled bool
}

func (*fakeScopedInstances) Ensure(context.Context, k8s.EnsureSpec) (*v1alpha1.AgentInstance, error) {
	return nil, nil
}

func (*fakeScopedInstances) Stop(context.Context, string, string, time.Duration) (*v1alpha1.AgentInstance, error) {
	return nil, nil
}

func (*fakeScopedInstances) WithdrawAttempt(context.Context, string, string, string, string) (*v1alpha1.AgentInstance, bool, error) {
	return nil, false, nil
}
func (*fakeScopedInstances) Delete(context.Context, string, string) error { return nil }
func (*fakeScopedInstances) WaitResult(context.Context, string, string, func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
	return k8s.Result{}, nil
}

func (*fakeScopedInstances) WaitStopped(context.Context, string, string) (k8s.Result, error) {
	return k8s.Result{}, nil
}
func (*fakeScopedInstances) WaitGone(context.Context, string) error { return nil }
func (f *fakeScopedInstances) WaitGoneFor(_ context.Context, tenantID, projectID, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waitGoneCalled = true
	f.deletedTenant = tenantID
	f.deletedProject = projectID
	return f.verifyResult, nil
}

func (*fakeScopedInstances) Find(context.Context, string) (*v1alpha1.AgentInstance, error) {
	return nil, k8s.ErrNotFound
}

func (*fakeScopedInstances) FindDirect(context.Context, string) (*v1alpha1.AgentInstance, error) {
	return nil, k8s.ErrNotFound
}

func (*fakeScopedInstances) List(context.Context) ([]v1alpha1.AgentInstance, error) { return nil, nil }

func (*fakeScopedInstances) Dial(context.Context, string, uint32) (net.Conn, error) {
	return nil, nil
}

type memOperatorResultStore struct {
	mu    sync.Mutex
	snap  ResultSnapshot
	saves int
}

func (m *memOperatorResultStore) Load(context.Context) (ResultSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snap, nil
}

func (m *memOperatorResultStore) Save(_ context.Context, snap ResultSnapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves++
	m.snap = snap
	return nil
}

type captureSender struct {
	mu      sync.Mutex
	results []*tunnelv1.OperationResult
	failErr error
}

func (c *captureSender) Send(_ context.Context, msg *tunnelv1.AgentMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failErr != nil {
		return c.failErr
	}
	if r := msg.GetResult(); r != nil {
		c.results = append(c.results, cloneOperationResult(r))
	}
	return nil
}

func TestOperatorPersistsAndReplaysStorageAbsentVerified(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	inst := &fakeScopedInstances{verifyResult: true}
	store := &memOperatorResultStore{}
	sender := &captureSender{failErr: context.DeadlineExceeded}

	a := New(inst, nil, logger)
	if err := a.SetResultStore(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	a.SetSender(sender)
	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Delete{
			Delete: &tunnelv1.DeleteInstance{
				OperationId: "op_01test.1",
				InstanceId:  "ins_01test",
				TenantId:    "tnt_01test",
				ProjectId:   "prj_01test",
				FenceSeq:    3,
			},
		},
	})
	a.Wait()

	if !inst.waitGoneCalled || inst.deletedTenant != "tnt_01test" || inst.deletedProject != "prj_01test" {
		t.Fatalf("WaitGoneFor not called with tenant/project: %+v", inst)
	}
	store.mu.Lock()
	saved := store.snap.Pending["ins_01test"]
	saves := store.saves
	store.mu.Unlock()
	if saves == 0 || !saved.Ok || !saved.StorageAbsentVerified || saved.OperationID != "op_01test.1" {
		t.Fatalf("expected pre-send persisted StorageAbsentVerified=true, saves=%d saved=%+v", saves, saved)
	}

	restarted := New(inst, nil, logger)
	if err := restarted.SetResultStore(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	replaySender := &captureSender{}
	restarted.SetSender(replaySender)
	restarted.ReplayResults(context.Background(), true)

	if len(replaySender.results) != 1 || !replaySender.results[0].GetStorageAbsentVerified() || !replaySender.results[0].GetOk() {
		t.Fatalf("replayed results = %+v, want 1 result with StorageAbsentVerified=true", replaySender.results)
	}
}

func TestTunnelOnlyDeleteReceiptReplay(t *testing.T) {
	ctx := context.Background()
	msg := deleteCtrl("op_delete.1", instID, 5)
	msg.GetDelete().TenantId, msg.GetDelete().ProjectId = "tnt_test", "prj_test"
	store := &memOperatorResultStore{}
	inst := &fakeScopedInstances{verifyResult: false}
	agent := newStoreAgent(ctx, t, inst, store, &captureSender{failErr: context.DeadlineExceeded})
	execCtrl(ctx, agent, msg)
	saved := store.snap.Pending[instID]
	if !saved.Ok || !saved.Durable || saved.OperationID != "op_delete.1" || saved.StorageAbsentVerified || saved.FenceSeq != 5 {
		t.Fatalf("expected durable delegated deletion receipt, got %+v", saved)
	}
	replay := &captureSender{}
	restarted := newStoreAgent(ctx, t, inst, store, replay)
	restarted.ReplayResults(ctx, true)
	if len(replay.results) != 1 || !replay.results[0].GetOk() || replay.results[0].GetStorageAbsentVerified() || replay.results[0].GetOperationId() != saved.OperationID {
		t.Fatalf("unexpected delegated deletion replay: %+v", replay.results)
	}

	r := &recorder{}
	failed := newStoreAgent(ctx, t, inst, &failingResultStore{failErr: context.DeadlineExceeded}, r)
	result, status := run(t, failed, r, msg)
	if result.GetOk() || result.GetStorageAbsentVerified() || result.GetErrorCode() != "STATE_PERSIST_ERROR" || status.GetState() != StateDeleting {
		t.Fatalf("failed persistence must retain pending deletion: %+v %+v", result, status)
	}
}
