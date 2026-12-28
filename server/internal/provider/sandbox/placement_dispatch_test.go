package sandbox

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider"
)

type stubPlacementDriver struct {
	caps            provider.Capabilities
	ensureTokenCall atomic.Int32
	stopCalls       atomic.Int32
	lastStopAttempt string
	stopErr         error
	keepsData       bool
}

func (d *stubPlacementDriver) Capabilities() provider.Capabilities { return d.caps }
func (d *stubPlacementDriver) Check(context.Context, Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func (d *stubPlacementDriver) Ensure(context.Context, Target, provider.EnsureRequest) error {
	return nil
}

func (d *stubPlacementDriver) EnsureWithToken(context.Context, Target, provider.EnsureRequest, string) error {
	d.ensureTokenCall.Add(1)
	return nil
}

func (d *stubPlacementDriver) Stop(_ context.Context, _ Target, req provider.StopRequest) error {
	d.lastStopAttempt = req.AttemptID
	n := d.stopCalls.Add(1)
	if n == 1 && d.stopErr != nil {
		return d.stopErr
	}
	return nil
}

func (d *stubPlacementDriver) Delete(context.Context, Target, provider.DeleteRequest) error {
	return nil
}
func (d *stubPlacementDriver) KeepsData() bool { return d.keepsData }

func TestAttemptGateDoRetryOnError(t *testing.T) {
	var gate AttemptGate
	var calls int
	errTransient := errors.New("503 upstream busy")

	if err := gate.DoRetryOnError(context.Background(), "k1", func() error {
		calls++
		return errTransient
	}); !errors.Is(err, errTransient) {
		t.Fatalf("first call got %v, want %v", err, errTransient)
	}
	if err := gate.DoRetryOnError(context.Background(), "k1", func() error {
		calls++
		return nil
	}); err != nil {
		t.Fatalf("second call got %v, want nil", err)
	}
	if err := gate.DoRetryOnError(context.Background(), "k1", func() error {
		calls++
		return errors.New("should not execute")
	}); err != nil {
		t.Fatalf("third call got %v, want cached nil", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}

func TestExecutePlacementActionRetryAndRedaction(t *testing.T) {
	drv := &stubPlacementDriver{
		caps:      provider.Capabilities{Hibernate: provider.HibernateStop, Access: provider.AccessInstanceTunnel, Isolation: provider.IsolationProviderManaged, UserIsolation: true, Egress: provider.EgressTunnel, Persistence: provider.PersistenceDisk},
		stopErr:   errors.New("cloud api failed with key secret-api-key-999"),
		keepsData: true,
	}
	r := &Router{
		Drivers: map[string]Driver{"stub": drv},
		Lookup: func(context.Context, string, string) (Target, error) {
			return Target{ID: "tgt_1", TenantID: "tnt_1", Driver: "stub", APIKey: "secret-api-key-999"}, nil
		},
	}

	dispP0 := PlacementDispatch{
		Action: PlacementActionCreateHop, TenantID: "tnt_1", TargetID: "tgt_1",
		InstanceID: "ins_1", IntentID: "plm_1", AttemptID: "op_1.1", FenceSeq: 1,
	}
	err := r.ExecutePlacementAction(context.Background(), dispP0, PlacementActionRequest{
		Ensure: &provider.EnsureRequest{
			Instance: provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"},
			Env:      map[string]string{TokenEnv: "ogi_tok"},
		},
	}, func(context.Context, PlacementDispatch) error { return nil })
	if err != nil || drv.ensureTokenCall.Load() != 1 {
		t.Fatalf("P0 EnsureWithToken failed: err=%v calls=%d", err, drv.ensureTokenCall.Load())
	}

	dispP5 := PlacementDispatch{
		Action: PlacementActionStopOrDeallocate, TenantID: "tnt_1", TargetID: "tgt_1",
		InstanceID: "ins_1", PlacementID: "plm_1", AttemptID: "op_1.2", FenceSeq: 1,
	}
	err = r.ExecutePlacementAction(context.Background(), dispP5, PlacementActionRequest{
		Stop: &provider.StopRequest{Instance: provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}},
	}, func(context.Context, PlacementDispatch) error { return nil })
	if err == nil || strings.Contains(err.Error(), "secret-api-key-999") {
		t.Fatalf("expected redacted error on first stop, got %v", err)
	}
	if err := r.ExecutePlacementAction(context.Background(), dispP5, PlacementActionRequest{
		Stop: &provider.StopRequest{Instance: provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}},
	}, func(context.Context, PlacementDispatch) error { return nil }); err != nil {
		t.Fatalf("retry P5 stop failed: %v", err)
	}
	if drv.stopCalls.Load() != 2 {
		t.Fatalf("stopCalls = %d, want 2", drv.stopCalls.Load())
	}

	if err := r.ExecutePlacementAction(context.Background(), dispP5, PlacementActionRequest{
		Stop: &provider.StopRequest{Instance: provider.Instance{ID: "ins_1"}},
	}, func(context.Context, PlacementDispatch) error { return errors.New("fence stale") }); !errors.Is(err, ErrPlacementDispatchUnauthorized) {
		t.Fatalf("expected ErrPlacementDispatchUnauthorized, got %v", err)
	}

	if err := r.ExecutePlacementAction(context.Background(), dispP5, PlacementActionRequest{
		Stop: &provider.StopRequest{Instance: provider.Instance{ID: "ins_other", TenantID: "tnt_1", TargetID: "tgt_1"}},
	}, func(context.Context, PlacementDispatch) error { return nil }); !errors.Is(err, ErrPlacementDispatchUnauthorized) {
		t.Fatalf("expected mismatched instance_id rejection, got %v", err)
	}

	dispNoAttempt := PlacementDispatch{
		Action: PlacementActionStopOrDeallocate, TenantID: "tnt_1", TargetID: "tgt_1",
		InstanceID: "ins_1", PlacementID: "plm_1", AttemptID: "", FenceSeq: 2,
	}
	if err := r.ExecutePlacementAction(context.Background(), dispNoAttempt, PlacementActionRequest{
		Stop: &provider.StopRequest{
			Instance:  provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"},
			AttemptID: "forged-attempt",
		},
	}, func(context.Context, PlacementDispatch) error { return nil }); !errors.Is(err, ErrPlacementDispatchUnauthorized) {
		t.Fatalf("expected unauthorized rejection when dispatch AttemptID empty and request AttemptID non-empty, got %v", err)
	}
	if err := r.ExecutePlacementAction(context.Background(), dispNoAttempt, PlacementActionRequest{
		Stop: &provider.StopRequest{Instance: provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}},
	}, func(context.Context, PlacementDispatch) error { return nil }); err != nil {
		t.Fatalf("expected empty dispatch+request AttemptID to succeed, got %v", err)
	}
	if drv.lastStopAttempt != "" {
		t.Fatalf("driver received unexpected AttemptID %q, want empty", drv.lastStopAttempt)
	}

	var currentRev int64 = 10
	rRev := &Router{
		Drivers: map[string]Driver{"stub": drv},
		Lookup: func(context.Context, string, string) (Target, error) {
			return Target{ID: "tgt_1", TenantID: "tnt_1", Driver: "stub", ConfigurationRevision: currentRev, APIKey: "secret-api-key-999"}, nil
		},
	}
	dispBound := PlacementDispatch{
		Action: PlacementActionCreateHop, TenantID: "tnt_1", TargetID: "tgt_1",
		InstanceID: "ins_1", IntentID: "plm_1", AttemptID: "op_rev.1", FenceSeq: 1,
		ExpectedDriver: "stub", ExpectedConfigRevision: 10,
	}
	if err := rRev.ExecutePlacementAction(context.Background(), dispBound, PlacementActionRequest{
		Ensure: &provider.EnsureRequest{Instance: provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}},
	}, func(_ context.Context, got PlacementDispatch) error {
		if got.ResolvedDriver != "stub" || got.ResolvedConfigRevision != 10 {
			t.Fatalf("verifier got resolved=(%q,%d), want (stub,10)", got.ResolvedDriver, got.ResolvedConfigRevision)
		}
		return nil
	}); err != nil {
		t.Fatalf("matching expected revision rejected: %v", err)
	}
	currentRev = 11
	if err := rRev.ExecutePlacementAction(context.Background(), dispBound, PlacementActionRequest{
		Ensure: &provider.EnsureRequest{Instance: provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}},
	}, func(context.Context, PlacementDispatch) error { return nil }); !errors.Is(err, ErrPlacementDispatchUnauthorized) {
		t.Fatalf("expected ErrPlacementDispatchUnauthorized on configuration revision drift, got %v", err)
	}
}
