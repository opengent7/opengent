package operator

import (
	"context"
	"errors"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
)

type homeVerifyingFake struct {
	*fakeInstances
	owner string
}

func (f *homeVerifyingFake) VerifyHome(_ context.Context, s k8s.EnsureSpec, uid string) error {
	if uid == "" || s.AllowCreateData == nil || !*s.AllowCreateData || s.DataGeneration != 0 || s.DataOwnerOpID != f.owner {
		return errProviderAuthorizationTest
	}
	return nil
}

var errProviderAuthorizationTest = errors.New("invalid test data authorization")

func TestOperatorReportsProtectedHomeReceiptAndCapability(t *testing.T) {
	f := newFake()
	owner := "op_01j9z3k6x8q2w5e7r9t1y3u5i7"
	inst := &homeVerifyingFake{fakeInstances: f, owner: owner}
	a, r := newAgentFor(inst, false)
	attempt := owner + ".1"
	allow := true
	msg := ensureMsg(attempt)
	msg.GetEnsure().AllowCreateData = &allow
	msg.GetEnsure().DataGeneration = 0
	msg.GetEnsure().DataOwnerOpId = owner
	res, _ := run(t, a, r, msg)
	if !res.GetOk() || !res.GetDataVerified() || res.GetDataGeneration() != 0 || res.GetDataOwnerOpId() != owner {
		t.Fatalf("protected Ensure result = %+v", res)
	}
	if !a.NodeInfo().GetDataProtection() {
		t.Fatal("operator did not advertise dataProtection")
	}
	stored := toStoredOperatorResult(res, 1, true)
	if roundTrip := stored.toProto(); !sameResult(res, roundTrip) {
		t.Fatalf("protected receipt was not preserved by the result store: %+v", roundTrip)
	}
	if ai := f.items[instID]; ai == nil || ai.Spec.DataGeneration != 0 || ai.Spec.DataOwnerOpID != owner || ai.Spec.AllowCreateData == nil || !*ai.Spec.AllowCreateData {
		t.Fatalf("protected fields did not reach AgentInstance: %+v", ai)
	}
}

func TestLegacyOperatorDoesNotAdvertiseProtectedData(t *testing.T) {
	a, _ := newAgentFor(newFake(), false)
	if a.NodeInfo().GetDataProtection() {
		t.Fatal("legacy instances without PVC ownership verification must not advertise dataProtection")
	}
}
