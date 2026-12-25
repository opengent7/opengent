package nodeagent

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type protectedFakeProvider struct {
	*fakeProvider
	protectedCalls int
	lastGeneration int32
	lastOwner      string
	lastAllow      bool
	missing        bool
	unverified     bool
}

func (p *protectedFakeProvider) EnsureWithDataProtection(ctx context.Context, spec docker.Spec, generation int32, owner string, allow bool) (string, bool, error) {
	p.protectedCalls++
	p.lastGeneration, p.lastOwner, p.lastAllow = generation, owner, allow
	if p.missing && !allow {
		return "", false, provider.ErrDataAuthorization
	}
	if err := p.Ensure(ctx, spec); err != nil {
		return "", false, err
	}
	return "container-1", !p.unverified, nil
}

func TestProtectedEnsurePersistsAuthorizationAndReplaysReceipt(t *testing.T) {
	stateDir := t.TempDir()
	owner := ids.New(ids.Operation)
	op := owner + ".1"
	prov := &protectedFakeProvider{fakeProvider: newFake()}
	h := newNodeHarness(t, prov, stateDir)
	allow := true
	msg := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op, InstanceId: "ins_data", TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
		AllowCreateData: &allow, DataGeneration: 0, DataOwnerOpId: owner,
	}}}
	res := h.run(msg)
	if !res.GetOk() || !res.GetDataVerified() || res.GetDataGeneration() != 0 || res.GetDataOwnerOpId() != owner {
		t.Fatalf("protected result = %+v", res)
	}
	if prov.protectedCalls != 1 || !prov.lastAllow || prov.lastOwner != owner {
		t.Fatalf("protected provider request = calls %d owner %q allow %v", prov.protectedCalls, prov.lastOwner, prov.lastAllow)
	}

	restarted := h.reload(prov)
	ch := restarted.ch
	restarted.a.ReplayResults(context.Background(), true)
	replayed := next(t, ch).GetResult()
	if !replayed.GetOk() || !replayed.GetDataVerified() || replayed.GetDataGeneration() != 0 || replayed.GetDataOwnerOpId() != owner {
		t.Fatalf("replayed protected result = %+v", replayed)
	}
}

func TestProtectedEnsureRejectsCrossOwnerRetryBeforeProvider(t *testing.T) {
	stateDir := t.TempDir()
	owner := ids.New(ids.Operation)
	prov := &protectedFakeProvider{fakeProvider: newFake()}
	h := newNodeHarness(t, prov, stateDir)
	allow := true
	first := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: owner + ".1", InstanceId: "ins_data_owner", TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
		AllowCreateData: &allow, DataGeneration: 0, DataOwnerOpId: owner,
	}}}
	assertResOK(t, h.run(first), owner+".1", "initial protected ensure")
	calls := prov.protectedCalls
	other := ids.New(ids.Operation)
	falseAllow := false
	second := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: other + ".1", InstanceId: "ins_data_owner", TenantId: "tnt_1", Image: "img:1", FenceSeq: 2,
		AllowCreateData: &falseAllow, DataGeneration: 0, DataOwnerOpId: other,
	}}}
	assertResErr(t, h.run(second), provider.CodeDataAuthorization, "cross-owner protected ensure")
	if prov.protectedCalls != calls {
		t.Fatalf("cross-owner retry called provider: %d -> %d", calls, prov.protectedCalls)
	}
}

func protectedEnsure(owner string, allow bool) *tunnelv1.ControlMessage {
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: owner + ".1", InstanceId: "ins_protected", TenantId: "tnt_1", FenceSeq: 1, Image: "img:1", AllowCreateData: &allow, DataOwnerOpId: owner,
	}}}
}

func TestProtectedEnsureRetryCannotRecreateMissingData(t *testing.T) {
	for _, verified := range []bool{true, false} {
		owner := ids.New(ids.Operation)
		p := &protectedFakeProvider{fakeProvider: newFake(), unverified: !verified}
		h := newNodeHarness(t, p, t.TempDir())
		msg := protectedEnsure(owner, true)
		if res := h.run(msg); res.GetOk() != verified || res.GetDataVerified() != verified || !p.lastAllow {
			t.Fatalf("first receipt %+v allow=%v", res, p.lastAllow)
		}
		p.unverified = false
		p.missing = true
		msg.GetEnsure().OperationId = owner + ".2"
		msg.GetEnsure().FenceSeq++
		h = h.reload(p)
		assertResErr(t, h.run(msg), provider.CodeDataAuthorization, "retry after losing volume")
		if p.lastAllow || p.protectedCalls != 2 {
			t.Fatalf("repeated creation authorization after restart: %+v", p)
		}
		p.missing = false
		verify := protectedEnsure(owner, false)
		verify.GetEnsure().OperationId = ids.New(ids.Operation) + ".1"
		verify.GetEnsure().FenceSeq = 3
		assertResOK(t, h.run(verify), verify.GetEnsure().GetOperationId(), "reconcile existing owned storage")
		if p.lastAllow || p.lastOwner != owner {
			t.Fatalf("verification changed owner or grant: %+v", p)
		}
	}
}

func TestProtectedEnsureRejectsInvalidAuthorization(t *testing.T) {
	owner := ids.New(ids.Operation)
	for name, mutate := range map[string]func(*tunnelv1.EnsureInstance){
		"missing owner":        func(e *tunnelv1.EnsureInstance) { e.DataOwnerOpId = ""; *e.AllowCreateData = false },
		"bad owner":            func(e *tunnelv1.EnsureInstance) { e.DataOwnerOpId = "op_bad"; *e.AllowCreateData = false },
		"different creator":    func(e *tunnelv1.EnsureInstance) { e.OperationId = ids.New(ids.Operation) + ".1" },
		"negative generation":  func(e *tunnelv1.EnsureInstance) { e.DataGeneration = -1 },
		"missing tenant":       func(e *tunnelv1.EnsureInstance) { e.TenantId = "" },
		"missing fence":        func(e *tunnelv1.EnsureInstance) { e.FenceSeq = 0 },
		"ephemeral":            func(e *tunnelv1.EnsureInstance) { e.Ephemeral = true },
		"noncanonical attempt": func(e *tunnelv1.EnsureInstance) { e.OperationId = owner + ".01" },
		"oversize attempt":     func(e *tunnelv1.EnsureInstance) { e.OperationId = owner + ".2147483648" },
		"incomplete upgrade":   func(e *tunnelv1.EnsureInstance) { e.AllowCreateData = nil },
	} {
		t.Run(name, func(t *testing.T) {
			p := &protectedFakeProvider{fakeProvider: newFake()}
			h := newNodeHarness(t, p, t.TempDir())
			msg := protectedEnsure(owner, true)
			mutate(msg.GetEnsure())
			assertResErr(t, h.run(msg), provider.CodeDataAuthorization, name)
			if p.protectedCalls != 0 {
				t.Fatal("invalid request called provider")
			}
		})
	}
}

func TestProtectedEnsureGateAndCancellation(t *testing.T) {
	owner := ids.New(ids.Operation)
	p := &protectedFakeProvider{fakeProvider: newFake()}
	h := newNodeHarness(t, p, t.TempDir())
	msg := protectedEnsure(owner, true)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h.a.HandleControl(ctx, msg)
	h.a.Wait()
	if p.protectedCalls != 0 {
		t.Fatal("cancelled request reached provider")
	}
	h.a.SetEnsureGate(NewEnsureGate(func(context.Context) error { return errors.New("unhealthy") }))
	res := h.run(msg)
	assertResErr(t, res, "HOST_FIREWALL_UNHEALTHY", "preflight rejection")
	if res.GetDataOwnerOpId() != owner || res.GetDataVerified() || p.protectedCalls != 0 {
		t.Fatalf("preflight receipt %+v", res)
	}
	h.a.SetEnsureGate(nil)
	msg.GetEnsure().OperationId = owner + ".2"
	msg.GetEnsure().FenceSeq++
	assertResOK(t, h.run(msg), owner+".2", "retry after preflight")
	if !p.lastAllow {
		t.Fatal("preflight consumed creation grant")
	}
	h.a.SetEnsureGate(NewEnsureGate(func(context.Context) error { return errors.New("unhealthy again") }))
	if duplicate := h.run(msg); duplicate.GetDataOwnerOpId() != "" || duplicate.GetDataVerified() {
		t.Fatalf("duplicate rejection returned a consumed grant: %v", duplicate)
	}
}

type repairProvider struct{ *protectedFakeProvider }

func (*repairProvider) SupportsInPlaceIdentityRepair() bool { return true }

func TestProtectedEnsureNegotiationAndWAL(t *testing.T) {
	owner := ids.New(ids.Operation)
	for _, tc := range []struct {
		name         string
		backend      Provider
		dir          string
		data, repair bool
	}{
		{"legacy backend", newFake(), t.TempDir(), false, false},
		{"no persistence", &repairProvider{&protectedFakeProvider{fakeProvider: newFake()}}, "", false, false},
		{"unreadable WAL", &repairProvider{&protectedFakeProvider{fakeProvider: newFake()}}, newBlockerFile(t), false, false},
		{"storage only", &protectedFakeProvider{fakeProvider: newFake()}, t.TempDir(), true, false},
		{"supported repair", &repairProvider{&protectedFakeProvider{fakeProvider: newFake()}}, t.TempDir(), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newNodeHarness(t, tc.backend, tc.dir)
			info := h.a.NodeInfo()
			if info.GetDataProtection() != tc.data || info.GetInPlaceIdentityRepair() != tc.repair {
				t.Fatalf("capabilities data=%v repair=%v", info.GetDataProtection(), info.GetInPlaceIdentityRepair())
			}
			msg := protectedEnsure(owner, false)
			msg.GetEnsure().InPlaceIdentityRepair = true
			if !tc.repair {
				assertResErr(t, h.run(msg), provider.CodeDataProtectionUnsupported, "unsupported repair")
				return
			}
			assertResOK(t, h.run(msg), owner+".1", "verification-only repair")
			*msg.GetEnsure().AllowCreateData = true
			assertResErr(t, h.run(msg), provider.CodeDataAuthorization, "repair may not create storage")
		})
	}
}

func TestProtectedEnsureGenerationsAndDowngrade(t *testing.T) {
	p := &protectedFakeProvider{fakeProvider: newFake()}
	h := newNodeHarness(t, p, t.TempDir())
	owner, nextOwner := ids.New(ids.Operation), ids.New(ids.Operation)
	first := protectedEnsure(owner, false)
	assertResOK(t, h.run(first), owner+".1", "adopt verified legacy storage")
	if p.lastAllow {
		t.Fatal("legacy upgrade may not recreate storage")
	}
	legacy := protectedEnsure(owner, false)
	legacy.GetEnsure().AllowCreateData = nil
	legacy.GetEnsure().DataOwnerOpId = ""
	legacy.GetEnsure().FenceSeq = 2
	assertResErr(t, h.run(legacy), provider.CodeDataAuthorization, "legacy downgrade")
	nextMsg := protectedEnsure(nextOwner, true)
	e := nextMsg.GetEnsure()
	e.DataGeneration = 1
	e.FenceSeq = 2
	e.TenantId = "different"
	assertResErr(t, h.run(nextMsg), provider.CodeDataAuthorization, "different tenant")
	e.TenantId = "tnt_1"
	assertResOK(t, h.run(nextMsg), nextOwner+".1", "new generation")
	if p.lastGeneration != 1 || !p.lastAllow || p.lastOwner != nextOwner {
		t.Fatalf("unexpected generation grant %+v", p)
	}
	h = h.reload(p)
	e.OperationId = ids.New(ids.Operation) + ".1"
	e.DataGeneration = 0
	e.FenceSeq = 3
	*e.AllowCreateData = false
	assertResErr(t, h.run(nextMsg), provider.CodeDataAuthorization, "late generation with newer fence")
	if p.protectedCalls != 2 {
		t.Fatalf("provider calls = %d", p.protectedCalls)
	}
}

func TestProtectedEnsureRejectsInvalidWALAndTombstone(t *testing.T) {
	owner := ids.New(ids.Operation)
	rec := &instanceOpRecord{DataDispatched: true, DataVerified: true, DataOwnerOpID: owner, DataTenantID: "tnt_1", MaxFenceSeq: 1, Deleted: true}
	tomb, ok := buildDeletedTombstone(rec)
	if !ok {
		t.Fatal("missing deletion watermark")
	}
	tr := newOpTracker()
	tr.deletedTombstones = map[string]deletedTombstone{"ins_protected": tomb}
	tr.tombstoneOrder = []string{"ins_protected"}
	msg := protectedEnsure(owner, true).GetEnsure()
	msg.FenceSeq = 2
	var grant bool
	if err := tr.beginInternal(msg.InstanceId, "ensure", msg.OperationId, "", 2, "", false, msg, &grant); !errors.Is(err, provider.ErrDataAuthorization) || grant {
		t.Fatalf("deleted generation recreated err=%v grant=%v", err, grant)
	}
	rec.LastResult = &storedResult{Ok: true, DataVerified: true, DataOwnerOpID: ids.New(ids.Operation)}
	if err := validateInstanceOpRecord("ins_protected", rec); err == nil {
		t.Fatal("WAL accepted a different owner")
	}
	p := &protectedFakeProvider{fakeProvider: newFake()}
	h := newNodeHarness(t, p, t.TempDir())
	h.a.ops.statePath = filepath.Join(newBlockerFile(t), opStateFileName)
	assertResErr(t, h.run(protectedEnsure(owner, true)), "STATE_PERSIST_ERROR", "grant persistence failed")
	if p.protectedCalls != 0 {
		t.Fatal("provider called before grant persisted")
	}
}

type ensureWire struct {
	tunnel.NodeControl
	message *tunnelv1.ControlMessage
}

func (w *ensureWire) Send(_ context.Context, _ string, msg *tunnelv1.ControlMessage) error {
	payload, err := proto.Marshal(msg)
	if err != nil {
		return err
	}
	w.message = &tunnelv1.ControlMessage{}
	return proto.Unmarshal(payload, w.message)
}

func TestProtectedEnsureWirePresence(t *testing.T) {
	owner := ids.New(ids.Operation)
	for _, tc := range []struct {
		name             string
		protected, allow bool
	}{
		{"legacy", false, true}, {"verify", true, false}, {"create", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &ensureWire{}
			r := provider.EnsureRequest{
				AttemptID: owner + ".1", Instance: provider.Instance{ID: "ins_data", TenantID: "tnt_1", NodeID: "nod_test"},
				DataProtection: tc.protected, AllowCreateData: tc.allow, DataGeneration: 7, DataOwnerOpID: owner, FenceSeq: 1,
			}
			if err := node.New(w).Ensure(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			e := w.message.GetEnsure()
			if (e.AllowCreateData != nil) != tc.protected {
				t.Fatalf("allow_create_data presence %+v", e)
			}
			p := &protectedFakeProvider{fakeProvider: newFake()}
			h := newNodeHarness(t, p, t.TempDir())
			res := h.run(w.message)
			assertResOK(t, res, owner+".1", "wire ensure")
			if tc.protected {
				if !res.GetDataVerified() || res.GetDataGeneration() != 7 || res.GetDataOwnerOpId() != owner || p.lastAllow != tc.allow || p.protectedCalls != 1 {
					t.Fatalf("receipt %+v provider %+v", res, p)
				}
			} else if res.GetDataVerified() || res.GetDataGeneration() != 0 || res.GetDataOwnerOpId() != "" || p.protectedCalls != 0 {
				t.Fatalf("legacy request gained data protection %+v", res)
			}
		})
	}
}

func TestStopNotDispatchedPreservesDeletedOnDataProtectedRecords(t *testing.T) {
	verifyMsg := func(inst, opID, owner string, gen int32, fence uint64) *tunnelv1.EnsureInstance {
		allow := false
		return &tunnelv1.EnsureInstance{
			OperationId: opID, InstanceId: inst, TenantId: "tnt_1",
			AllowCreateData: &allow, DataGeneration: gen, DataOwnerOpId: owner, FenceSeq: fence,
		}
	}

	t.Run("in_memory_deleted_record", func(t *testing.T) {
		tr := newOpTracker()
		owner, delOp, stopOp, reenterOp := ids.New(ids.Operation), ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
		var grant bool
		if err := tr.beginInternal("ins_dp", "ensure", owner+".1", "", 1, "", false, verifyMsg("ins_dp", owner+".1", owner, 1, 1), &grant); err != nil {
			t.Fatal(err)
		}
		if err := tr.record("ins_dp", "delete", delOp, 2, &tunnelv1.OperationResult{OperationId: delOp, Ok: true}); err != nil {
			t.Fatal(err)
		}
		if err := tr.recordPreDispatchStopRejection("ins_dp", stopOp, 3, &tunnelv1.OperationResult{
			OperationId: stopOp, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "missing expected_run_op_id",
		}); err != nil {
			t.Fatal(err)
		}
		if rec := tr.instances["ins_dp"]; rec == nil || !rec.Deleted {
			t.Fatalf("STOP_NOT_DISPATCHED cleared Deleted on data-protected record: %+v", rec)
		}
		if err := tr.beginInternal("ins_dp", "ensure", reenterOp, "", 4, "", false, verifyMsg("ins_dp", reenterOp, owner, 1, 4), &grant); !errors.Is(err, provider.ErrDataAuthorization) {
			t.Fatalf("same-generation re-entry after STOP_NOT_DISPATCHED returned %v, want ErrDataAuthorization", err)
		}
	})

	t.Run("restored_from_tombstone", func(t *testing.T) {
		tr := newOpTracker()
		owner, stopOp, reenterOp := ids.New(ids.Operation), ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
		tr.deletedTombstones["ins_dp_tomb"] = deletedTombstone{
			MaxFenceSeq: 5, DataGeneration: 2, DataOwnerOpID: owner, DataTenantID: "tnt_1",
		}
		tr.tombstoneOrder = []string{"ins_dp_tomb"}
		if err := tr.recordPreDispatchStopRejection("ins_dp_tomb", stopOp, 6, &tunnelv1.OperationResult{
			OperationId: stopOp, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "missing runtime token",
		}); err != nil {
			t.Fatal(err)
		}
		if rec := tr.instances["ins_dp_tomb"]; rec == nil || !rec.Deleted || !rec.DataDispatched {
			t.Fatalf("STOP_NOT_DISPATCHED cleared Deleted on tombstoned data-protected record: %+v", rec)
		}
		var grant bool
		if err := tr.beginInternal("ins_dp_tomb", "ensure", reenterOp, "", 7, "", false, verifyMsg("ins_dp_tomb", reenterOp, owner, 2, 7), &grant); !errors.Is(err, provider.ErrDataAuthorization) {
			t.Fatalf("same-generation re-entry after tombstoned STOP_NOT_DISPATCHED returned %v, want ErrDataAuthorization", err)
		}
	})
}
