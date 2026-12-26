package oginit

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func NewRevocationTestServer(t *testing.T) (*Server, Request) {
	t.Helper()
	s, req := projectionServer(t)
	s.Agent = &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: s.ManagedProjectionPath}
	s.RuntimeReady = func(context.Context) bool { return true }
	return s, req
}

func startRevocableProjection(t *testing.T) (*Server, Request, domain.CapabilityRevocation) {
	t.Helper()
	s, req := NewRevocationTestServer(t)
	r := s.Handle(t.Context(), req)
	if !r.OK || !projectionMatches(r.PolicyReceipt, req.ManagedProjection) {
		t.Fatalf("start failed: %v", r.Error)
	}
	p := req.ManagedProjection
	return s, req, domain.CapabilityRevocation{BootEpoch: r.OgInitBootEpoch, RunOpID: p.RunOpID, ConfigSeq: p.ConfigSeq, PolicyGeneration: p.PolicyGeneration, CapabilityRevision: p.CapabilityRevision}
}

func TestCapabilityRevocationWire(t *testing.T) {
	t.Parallel()
	s, _, rev := startRevocableProjection(t)
	body, err := json.Marshal(map[string]any{"op": "revoke_capabilities", "capability_revocation": rev})
	if err != nil {
		t.Fatal(err)
	}
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		res := s.Handle(t.Context(), req)
		if !res.OK || res.PolicyReceipt != nil {
			t.Fatalf("revocation did not receive an independent acknowledgement: %s", res.Error)
		}
		ack, err := json.Marshal(res)
		var got struct {
			Revocation *domain.CapabilityRevocation `json:"capability_revocation"`
		}
		if err != nil || json.Unmarshal(ack, &got) != nil || got.Revocation == nil || *got.Revocation != rev {
			t.Fatal("missing exact acknowledgement")
		}
		checkRevoked(t, s, rev)
	}
	if rt := s.Runtime.(*fakeRuntime); !rt.running || rt.starts != 1 || rt.stops != 0 {
		t.Fatal("revocation disrupted T3")
	}
}

func checkRevoked(t *testing.T, s *Server, rev domain.CapabilityRevocation) {
	t.Helper()
	raw, err := os.ReadFile(s.ManagedProjectionPath)
	var marker map[string]any
	if err != nil || json.Unmarshal(raw, &marker) != nil || len(marker) != 5 || marker["revoked"] != true || marker["run_op_id"] != rev.RunOpID || marker["config_seq"] != float64(rev.ConfigSeq) || marker["policy_generation"] != float64(rev.PolicyGeneration) || marker["capability_revision"] != float64(rev.CapabilityRevision) {
		t.Fatal("missing generation-specific denial record")
	}
	if _, err := loadManagedProjectionFile(s.ManagedProjectionPath); err == nil {
		t.Fatal("marker became a projection")
	}
	if st := s.Handle(t.Context(), Request{Op: OpStatus}).Status; st.PolicyReceipt != nil && st.PolicyReceipt.Loaded {
		t.Fatal("revoked status still loaded")
	}
}

func TestCapabilityRevocationGeneration(t *testing.T) {
	t.Parallel()
	s, old, rev := startRevocableProjection(t)
	for _, mutate := range []func(*domain.CapabilityRevocation){
		func(r *domain.CapabilityRevocation) { r.RunOpID = "other" },
		func(r *domain.CapabilityRevocation) { r.BootEpoch = "other" },
		func(r *domain.CapabilityRevocation) { r.ConfigSeq-- },
		func(r *domain.CapabilityRevocation) { r.ConfigSeq++ },
		func(r *domain.CapabilityRevocation) { r.PolicyGeneration-- },
		func(r *domain.CapabilityRevocation) { r.CapabilityRevision++ },
	} {
		stale := rev
		mutate(&stale)
		res := s.Handle(t.Context(), Request{Op: OpRevokeCapabilities, CapabilityRevocation: &stale})
		if res.OK || !res.Stale || res.CapabilityRevocation != nil || !projectionMatches(s.managedProjectionReceipt(), old.ManagedProjection) {
			t.Fatalf("stale revocation affected the current run: %+v", stale)
		}
	}
	revoke := Request{Op: OpRevokeCapabilities, CapabilityRevocation: &rev}
	if r := s.Handle(t.Context(), revoke); !r.OK {
		t.Fatal(r.Error)
	}
	next := old
	next.ConfigSeq++
	next.RunOpID = "run-2"
	next.ManagedProjection = testProjection(t, next.RunOpID, next.ConfigSeq)
	for _, attempt := range []Request{
		old,
		{Op: OpStartRuntime, ManagedPolicy: old.ManagedPolicy, ConfigSeq: next.ConfigSeq},
		{Op: OpSyncCapabilities, RunOpID: old.RunOpID, ConfigSeq: old.ConfigSeq, Capabilities: json.RawMessage(`{"revision":0}`)},
		{Op: OpSyncModels, RunOpID: old.RunOpID, ManagedPolicy: old.ManagedPolicy, ManagedProjection: testProjection(t, old.RunOpID, next.ConfigSeq), ConfigSeq: next.ConfigSeq},
		next,
	} {
		for _, warm := range []bool{false, true} {
			attempt.AllowWarm = warm
			if r := s.Handle(t.Context(), attempt); r.OK {
				t.Fatalf("revoked run accepted %s warm=%v", attempt.Op, warm)
			}
			checkRevoked(t, s, rev)
		}
	}
	next.ManagedProjection.CapabilityRevision = 1
	next.ManagedProjection.NormalizedDigest, _ = domain.ManagedProjectionDigest(next.ManagedProjection)
	next.Capabilities = json.RawMessage(`{"revision":1}`)
	next.AllowWarm = true
	if r := s.Handle(t.Context(), next); r.OK {
		t.Fatal("warm operation lifted denial")
	}
	if rt := s.Runtime.(*fakeRuntime); rt.stops != 0 || rt.starts != 1 {
		t.Fatal("revocation restarted T3")
	}
	next.AllowWarm = false
	a := s.Agent.(*observingProjectionAgent)
	a.reject = true
	if r := s.Handle(t.Context(), next); r.OK || r.PolicyReceipt == nil || r.PolicyReceipt.Loaded {
		t.Fatal("unobserved projection accepted")
	}
	checkRevoked(t, s, rev)
	a.reject = false
	if r := s.Handle(t.Context(), next); !r.OK || r.Warm || !projectionMatches(r.PolicyReceipt, next.ManagedProjection) {
		t.Fatalf("cold recovery failed: %s", r.Error)
	}
	if r := s.Handle(t.Context(), revoke); r.OK || !r.Stale || !projectionMatches(s.managedProjectionReceipt(), next.ManagedProjection) {
		t.Fatal("delayed retry revoked the replacement")
	}
}

func TestCapabilityRevocationMissingOrUnsafe(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"absent", "corrupt", "symlink"} {
		t.Run(damage, func(t *testing.T) {
			s, old, rev := startRevocableProjection(t)
			path := s.ManagedProjectionPath
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			switch damage {
			case "corrupt":
				if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(s.ManagedPolicyPath, path); err != nil {
					t.Fatal(err)
				}
			}
			if st := s.Handle(t.Context(), Request{Op: OpStatus}).Status; st.PolicyReceipt == nil || st.PolicyReceipt.Loaded {
				t.Fatal("damaged projection reported as loaded")
			}
			revoke := Request{Op: OpRevokeCapabilities, CapabilityRevocation: &rev}
			if damage == "symlink" {
				if r := s.Handle(t.Context(), revoke); r.OK || r.CapabilityRevocation != nil {
					t.Fatal("unsafe path acknowledged")
				}
				if r := s.Handle(t.Context(), old); r.OK {
					t.Fatal("failed write allowed old startup")
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if r := s.Handle(t.Context(), revoke); !r.OK {
				t.Fatal(r.Error)
			}
			checkRevoked(t, s, rev)
			s.Runtime.(*fakeRuntime).restarts++
			if r := s.Handle(t.Context(), revoke); !r.OK {
				t.Fatal("lost reply retry after T3 restart failed")
			}
			checkRevoked(t, s, rev)
			fresh := &Server{Agent: s.Agent, Runtime: &fakeRuntime{}, Logger: quiet, ManagedPolicyPath: s.ManagedPolicyPath, ManagedProjectionPath: path, RuntimeReady: s.RuntimeReady}
			if r := fresh.Handle(t.Context(), old); r.OK || fresh.Runtime.Status().RuntimeRunning {
				t.Fatal("supervisor restart lost revocation")
			}
			if r := fresh.Handle(t.Context(), revoke); r.OK || !r.Stale {
				t.Fatal("old boot acknowledged")
			}
			checkRevoked(t, fresh, rev)
		})
	}
}

func TestCapabilityRevocationUnmanaged(t *testing.T) {
	t.Parallel()
	_, _, rev := startRevocableProjection(t)
	local := &Server{Agent: &fakeAgent{}, Runtime: &fakeRuntime{}, Logger: quiet}
	if r := local.Handle(t.Context(), Request{Op: OpRevokeCapabilities, CapabilityRevocation: &rev}); r.OK {
		t.Fatal("unmanaged runtime accepted revocation")
	}
	if r := local.Handle(t.Context(), Request{Op: OpStartRuntime}); !r.OK {
		t.Fatal(r.Error)
	}
}

func TestCapabilityRevocationAfterUnconfirmedReload(t *testing.T) {
	t.Parallel()
	s, old, rev := startRevocableProjection(t)
	hot := old
	hot.Op = OpSyncModels
	hot.ConfigSeq++
	hot.ManagedProjection = testProjection(t, old.RunOpID, hot.ConfigSeq)
	s.Agent.(*observingProjectionAgent).reject = true
	if res := s.Handle(t.Context(), hot); res.OK || res.PolicyReceipt == nil || res.PolicyReceipt.ConfigSeq != hot.ConfigSeq {
		t.Fatal("expected a pending model reload")
	}
	stale := rev
	stale.ConfigSeq = hot.ConfigSeq
	if res := s.Handle(t.Context(), Request{Op: OpRevokeCapabilities, CapabilityRevocation: &stale}); res.OK || !res.Stale {
		t.Fatal("unconfirmed generation was treated as applied")
	}
	if res := s.Handle(t.Context(), Request{Op: OpRevokeCapabilities, CapabilityRevocation: &rev}); !res.OK {
		t.Fatal(res.Error)
	}
	checkRevoked(t, s, rev)
	st := s.Handle(t.Context(), Request{Op: OpStatus}).Status
	if st.ObservedConfigSeq != old.ConfigSeq || st.PolicyReceipt.ConfigSeq != hot.ConfigSeq || st.AppliedPolicyRunOpID != old.RunOpID || st.RunOpID != old.RunOpID {
		t.Fatal("revocation lost the applied generation or pending sequence fence")
	}
}

func TestCapabilityRevocationConcurrentRetry(t *testing.T) {
	t.Parallel()
	s, old, rev := startRevocableProjection(t)
	revoke := Request{Op: OpRevokeCapabilities, CapabilityRevocation: &rev}
	if r := s.Handle(t.Context(), revoke); !r.OK {
		t.Fatal(r.Error)
	}
	old.AllowWarm = true
	responses := make(chan Response, 8)
	for range cap(responses) {
		go func() {
			responses <- s.Handle(t.Context(), revoke)
		}()
	}
	if r := s.Handle(t.Context(), old); r.OK {
		t.Error("warm replay during revocation")
	}
	for range cap(responses) {
		if r := <-responses; !r.OK || r.CapabilityRevocation == nil || *r.CapabilityRevocation != rev {
			t.Error("lost concurrent acknowledgement")
		}
	}
	checkRevoked(t, s, rev)
}

func TestCapabilityRevocationColdPolicyGeneration(t *testing.T) {
	t.Parallel()
	s, old, rev := startRevocableProjection(t)
	if r := s.Handle(t.Context(), Request{Op: OpRevokeCapabilities, CapabilityRevocation: &rev}); !r.OK {
		t.Fatal(r.Error)
	}
	rt := s.Runtime.(*fakeRuntime)
	rt.running = false
	next := old
	next.RunOpID = "run-2"
	next.ConfigSeq++
	next.ManagedProjection = testProjection(t, next.RunOpID, next.ConfigSeq)
	next.ManagedProjection.PolicyGeneration++
	next.ManagedProjection.NormalizedDigest, _ = domain.ManagedProjectionDigest(next.ManagedProjection)
	if r := s.Handle(t.Context(), next); !r.OK || r.Warm || !projectionMatches(r.PolicyReceipt, next.ManagedProjection) || rt.stops != 1 {
		t.Fatalf("new policy with unchanged capability digest failed cold recovery: %s", r.Error)
	}
}
