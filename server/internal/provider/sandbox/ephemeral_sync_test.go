package sandbox

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider"
)

type syncDeleteTestDriver struct {
	deleteCalled atomic.Bool
	deleteDone   atomic.Bool
	deleteErr    error
	absent       bool
}

func (d *syncDeleteTestDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Ephemeral: true}
}

func (d *syncDeleteTestDriver) Check(context.Context, Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func (d *syncDeleteTestDriver) Ensure(context.Context, Target, provider.EnsureRequest) error {
	return nil
}

func (d *syncDeleteTestDriver) Stop(context.Context, Target, provider.StopRequest) error { return nil }

func (d *syncDeleteTestDriver) Delete(_ context.Context, t Target, _ provider.DeleteRequest) error {
	d.deleteCalled.Store(true)
	defer d.deleteDone.Store(true)
	if d.deleteErr != nil {
		return errors.New("upstream error with secret=" + t.APIKey)
	}
	d.absent = true
	return nil
}

type syncDeleteVerifiableDriver struct {
	syncDeleteTestDriver
	verifyErr error
}

func (d *syncDeleteVerifiableDriver) VerifyEphemeralAbsent(_ context.Context, t Target, _ provider.Instance, _ string) (bool, error) {
	if d.verifyErr != nil {
		return false, errors.New("verify error with secret=" + t.APIKey)
	}
	return d.absent, nil
}

func TestRouterDeleteEphemeralSyncAndAbsenceSupport(t *testing.T) {
	ctx := context.Background()
	unverifiable := &syncDeleteTestDriver{}
	verifiable := &syncDeleteVerifiableDriver{}
	var reportCalled atomic.Bool

	router := &Router{
		Drivers: map[string]Driver{
			"plain":   unverifiable,
			"checked": verifiable,
		},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			if targetID == "tgt_checked" {
				return Target{ID: targetID, Driver: "checked", APIKey: "sk-super-secret-value-12345"}, nil
			}
			return Target{ID: targetID, Driver: "plain", APIKey: "sk-super-secret-value-12345"}, nil
		},
		Report: func(context.Context, string, error) error {
			reportCalled.Store(true)
			return nil
		},
	}

	instChecked := provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_checked", DataClass: "ephemeral"}
	instPlain := provider.Instance{ID: "ins_2", TenantID: "tnt_1", TargetID: "tgt_plain", DataClass: "ephemeral"}

	if !router.SupportsEphemeralAbsenceVerification(ctx, instChecked) {
		t.Fatal("expected SupportsEphemeralAbsenceVerification=true for verifiable driver")
	}
	if router.SupportsEphemeralAbsenceVerification(ctx, instPlain) {
		t.Fatal("expected SupportsEphemeralAbsenceVerification=false for unverifiable driver")
	}

	if err := router.DeleteEphemeralSync(ctx, provider.DeleteRequest{AttemptID: "op_epl_1.1", Instance: instChecked}); err != nil {
		t.Fatalf("DeleteEphemeralSync failed: %v", err)
	}
	if !verifiable.deleteDone.Load() {
		t.Fatal("DeleteEphemeralSync returned before driver Delete completed")
	}
	if reportCalled.Load() {
		t.Fatal("DeleteEphemeralSync must not invoke async operation Report")
	}
	absent, err := router.VerifyEphemeralAbsent(ctx, instChecked, "sbx_1")
	if err != nil || !absent {
		t.Fatalf("VerifyEphemeralAbsent = (%v, %v), want (true, nil)", absent, err)
	}

	verifiable.deleteErr = errors.New("boom")
	err = router.DeleteEphemeralSync(ctx, provider.DeleteRequest{AttemptID: "op_epl_1.2", Instance: instChecked})
	if err == nil || strings.Contains(err.Error(), "sk-super-secret-value-12345") {
		t.Fatalf("expected redacted error, got %v", err)
	}

	verifiable.verifyErr = errors.New("boom")
	absent, err = router.VerifyEphemeralAbsent(ctx, instChecked, "sbx_1")
	if absent || err == nil || strings.Contains(err.Error(), "sk-super-secret-value-12345") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("VerifyEphemeralAbsent = (%v, %v), want redacted error", absent, err)
	}
}
