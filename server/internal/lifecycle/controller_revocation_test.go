package lifecycle

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCapabilityRevocationProjectionFence(t *testing.T) {
	receipt := domain.PolicyReceipt{
		ProjectionVersion: domain.ManagedProjectionVersion, Loaded: true, NormalizedDigest: strings.Repeat("a", 64),
		RunOpID: "op_current", BootEpoch: "epoch", ConfigSeq: 8, PolicyGeneration: 2, CapabilityRevision: 7,
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	inst := sqlc.AgentInstance{
		CapabilityRevocationPending: true, PolicyRemotePending: true, PolicyGeneration: 4, PolicyReceiptSeq: 8, PolicyReceipt: raw,
		RuntimeRunOpID: text(receipt.RunOpID), T3MigrationObservedRunOpID: receipt.RunOpID, T3MigrationBootEpoch: receipt.BootEpoch,
		T3MigrationConfigSeq: 10, CapabilitySyncRevision: 7, CapabilityDesiredRevision: 9,
	}
	status := runtimeagent.StatusResponse{
		ManagedProjectionVersion: domain.ManagedProjectionVersion, ManagedPolicy: true, RuntimeRunning: true,
		DrainRunID: receipt.RunOpID, AppliedPolicyRunOpID: receipt.RunOpID, ObservedRunOpID: receipt.RunOpID,
		OgInitBootEpoch: receipt.BootEpoch, ObservedConfigSeq: receipt.ConfigSeq,
	}
	for _, tc := range []struct {
		name    string
		change  func(*sqlc.AgentInstance, *runtimeagent.StatusResponse)
		wantSeq int64
	}{
		{"control plane advanced", nil, 8},
		{"source marked within generation", func(i *sqlc.AgentInstance, _ *runtimeagent.StatusResponse) { i.PolicyGeneration = 2 }, 8},
		{"model response lost", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) {
			s.ObservedConfigSeq = 9
			s.PolicyReceipt.ConfigSeq = 9
		}, 9},
		{"unconfirmed model load", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) {
			s.PolicyReceipt.Loaded = false
			s.PolicyReceipt.ConfigSeq = 10
		}, 8},
		{"retry after denial", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) {
			s.PolicyReceipt.Loaded = false
			s.PolicyReceipt.Failures = []string{"capabilities_revoked"}
		}, 8},
		{"unrelated policy change", func(i *sqlc.AgentInstance, _ *runtimeagent.StatusResponse) { i.CapabilityRevocationPending = false }, 0},
		{"different supervisor", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.OgInitBootEpoch = "new" }, 0},
		{"different run", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.DrainRunID = "op_new" }, 0},
		{"different observed run", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.ObservedRunOpID = "op_new" }, 0},
		{"another policy", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.PolicyReceipt.PolicyGeneration++ }, 0},
		{"another capability", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.PolicyReceipt.CapabilityRevision++ }, 0},
		{"past projection", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.ObservedConfigSeq = 7 }, 0},
		{"future projection", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.ObservedConfigSeq = 11 }, 0},
		{"unconfirmed run", func(i *sqlc.AgentInstance, _ *runtimeagent.StatusResponse) { i.PolicyReceipt = nil }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i, s, r := inst, status, receipt
			s.PolicyReceipt = &r
			if tc.change != nil {
				tc.change(&i, &s)
			}
			req, err := capabilityRevocationFor(i, s)
			if tc.wantSeq == 0 {
				if !errors.Is(err, errManagedPolicyReceiptUnavailable) || req.Valid() {
					t.Fatalf("unsafe request: %+v err=%v", req, err)
				}
				return
			}
			want := domain.CapabilityRevocation{
				RunOpID: receipt.RunOpID, BootEpoch: receipt.BootEpoch, ConfigSeq: tc.wantSeq,
				PolicyGeneration: receipt.PolicyGeneration, CapabilityRevision: receipt.CapabilityRevision,
			}
			if err != nil || req != want || !req.Valid() {
				t.Fatalf("request=%+v err=%v", req, err)
			}
		})
	}
}
