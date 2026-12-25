package lifecycle

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestManagedPolicyReceiptValidationMatrix(t *testing.T) {
	valid := domain.PolicyReceipt{
		ProjectionVersion:  domain.ManagedProjectionVersion,
		RunOpID:            "run_current",
		BootEpoch:          "boot_current",
		ConfigSeq:          14,
		PolicyGeneration:   8,
		CapabilityRevision: 19,
		NormalizedDigest:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Loaded:             true,
	}

	cases := []struct {
		name   string
		change func(*domain.PolicyReceipt)
	}{
		{name: "accepted"},
		{name: "wrong protocol version", change: func(r *domain.PolicyReceipt) { r.ProjectionVersion++ }},
		{name: "missing run op", change: func(r *domain.PolicyReceipt) { r.RunOpID = "" }},
		{name: "boot run", change: func(r *domain.PolicyReceipt) { r.RunOpID = "boot:temporary" }},
		{name: "blank run", change: func(r *domain.PolicyReceipt) { r.RunOpID = " " }},
		{name: "blank epoch", change: func(r *domain.PolicyReceipt) { r.BootEpoch = " " }},
		{name: "legacy generation", change: func(r *domain.PolicyReceipt) { r.PolicyGeneration = 0 }},
		{name: "negative revision", change: func(r *domain.PolicyReceipt) { r.CapabilityRevision = -1 }},
		{name: "missing boot epoch", change: func(r *domain.PolicyReceipt) { r.BootEpoch = "" }},
		{name: "unsequenced", change: func(r *domain.PolicyReceipt) { r.ConfigSeq = 0 }},
		{name: "unloaded", change: func(r *domain.PolicyReceipt) { r.Loaded = false }},
		{name: "failed item", change: func(r *domain.PolicyReceipt) { r.Failures = []string{"settings"} }},
		{name: "retryable failure", change: func(r *domain.PolicyReceipt) { r.Retryable = true }},
		{name: "invalid digest", change: func(r *domain.PolicyReceipt) { r.NormalizedDigest = "not-a-digest" }},
		{name: "uppercase digest", change: func(r *domain.PolicyReceipt) {
			r.NormalizedDigest = "ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789"
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			receipt := valid
			if tc.change != nil {
				tc.change(&receipt)
			}
			got := validPolicyReceipt(&receipt)
			want := tc.change == nil
			if got != want {
				t.Fatalf("validPolicyReceipt() = %v, want %v", got, want)
			}
		})
	}

	if validPolicyReceiptEnvelope(&valid, "run_old", 14, 8, "boot_current") {
		t.Fatal("receipt with a different run operation was accepted")
	}
	if validPolicyReceiptEnvelope(&valid, "run_current", 14, 9, "boot_current") {
		t.Fatal("receipt from an older policy generation was accepted")
	}
	if validPolicyReceiptEnvelope(&valid, "run_current", 13, 8, "boot_current") {
		t.Fatal("receipt from an older config sequence was accepted")
	}
}

func TestPolicyReceiptMatchesInstanceRequiresCurrentHandshake(t *testing.T) {
	receipt := domain.PolicyReceipt{
		ProjectionVersion: domain.ManagedProjectionVersion,
		RunOpID:           "run_14",
		BootEpoch:         "boot_4",
		ConfigSeq:         14,
		PolicyGeneration:  8,
		NormalizedDigest:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Loaded:            true,
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	inst := sqlc.AgentInstance{
		PolicyReceipt:              raw,
		PolicyGeneration:           8,
		PolicyReceiptSeq:           14,
		RuntimeRunOpID:             pgtype.Text{String: "run_14", Valid: true},
		T3MigrationConfigSeq:       14,
		T3MigrationBootEpoch:       "boot_4",
		T3MigrationObservedRunOpID: "run_14",
	}
	if !policyReceiptMatchesInstance(inst, 8) {
		t.Fatal("matching current receipt was rejected")
	}
	inst.PolicyReceiptSeq--
	if policyReceiptMatchesInstance(inst, 8) {
		t.Fatal("stale receipt sequence was accepted")
	}
	inst.PolicyReceiptSeq++
	inst.RuntimeRunOpID.String = "run_15"
	if policyReceiptMatchesInstance(inst, 8) {
		t.Fatal("stale runtime was accepted")
	}
	inst.RuntimeRunOpID.String = "run_14"
	inst.PolicyGeneration = 9
	if policyReceiptMatchesInstance(inst, 9) {
		t.Fatal("receipt from previous policy generation was accepted")
	}
	inst.PolicyGeneration = 8
	inst.T3MigrationBootEpoch = "boot_old"
	if policyReceiptMatchesInstance(inst, 8) {
		t.Fatal("receipt from previous boot epoch was accepted")
	}
	inst.T3MigrationBootEpoch = "boot_4"
	inst.T3MigrationObservedRunOpID = "run_old"
	if policyReceiptMatchesInstance(inst, 8) {
		t.Fatal("receipt from previous run operation was accepted")
	}
}

func TestManagedPolicyWarmAndColdMatrix(t *testing.T) {
	receipt := domain.PolicyReceipt{
		ProjectionVersion: domain.ManagedProjectionVersion, Loaded: true,
		RunOpID: "op_current", BootEpoch: "epoch", ConfigSeq: 8, PolicyGeneration: 2, CapabilityRevision: 4,
		NormalizedDigest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	inst := sqlc.AgentInstance{
		PolicyGeneration: 2, PolicyReceipt: raw, PolicyReceiptSeq: 8, CapabilitySyncRevision: 4,
		RuntimeRunOpID: text(receipt.RunOpID), T3MigrationObservedRunOpID: receipt.RunOpID, T3MigrationConfigSeq: 8, T3MigrationBootEpoch: "epoch",
	}
	st := runtimeagent.StatusResponse{
		ManagedPolicy: true, ManagedProjectionVersion: domain.ManagedProjectionVersion, ConfigApplied: true, Ready: true, RuntimeRunning: true, DrainRunID: receipt.RunOpID, AppliedPolicyRunOpID: receipt.RunOpID,
		ObservedConfigSeq: 8, OgInitBootEpoch: "epoch", PolicyReceipt: &receipt,
	}
	if !canAdoptPolicy(inst, st) {
		t.Fatal("current policy could not be adopted")
	}
	for _, tc := range []struct {
		name   string
		change func(*sqlc.AgentInstance, *runtimeagent.StatusResponse)
	}{
		{"pending", func(i *sqlc.AgentInstance, _ *runtimeagent.StatusResponse) { i.PolicyRemotePending = true }},
		{"generation ABA", func(i *sqlc.AgentInstance, _ *runtimeagent.StatusResponse) { i.PolicyGeneration += 2 }},
		{"restart required", func(i *sqlc.AgentInstance, _ *runtimeagent.StatusResponse) { i.PolicyRestartRequiredAt.Valid = true }},
		{"missing status receipt", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.PolicyReceipt = nil }},
		{"conflicting digest", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) {
			s.PolicyReceipt.NormalizedDigest = "a" + receipt.NormalizedDigest[1:]
		}},
		{"stale runtime", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.DrainRunID = "op_old" }},
		{"boot changed", func(_ *sqlc.AgentInstance, s *runtimeagent.StatusResponse) { s.OgInitBootEpoch = "old" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i, status, observed := inst, st, receipt
			status.PolicyReceipt = &observed
			tc.change(&i, &status)
			if canAdoptPolicy(i, status) {
				t.Fatal("adopted an unconfirmed runtime")
			}
		})
	}
	cfg := runtimeagent.ConfigRequest{PolicyGeneration: 2, ConfigSeq: 9, RunOpID: "op_new"}
	next := receipt
	next.ConfigSeq, next.RunOpID = cfg.ConfigSeq, cfg.RunOpID
	result := runtimeagent.SyncResult{
		ObservedConfigSeq: 9, EffectiveRunOpID: cfg.RunOpID, AppliedPolicyRunOpID: cfg.RunOpID,
		OgInitBootEpoch: "epoch", PolicyReceipt: &next,
	}
	if !validConfigurationResult(inst, st, cfg, result, 4) {
		t.Fatal("valid cold receipt rejected")
	}
	for _, tc := range []struct {
		name   string
		change func(*runtimeagent.SyncResult)
	}{
		{"unsolicited warm", func(r *runtimeagent.SyncResult) { r.Warm = true }},
		{"unproven", func(r *runtimeagent.SyncResult) { r.PolicyReceipt = nil }},
		{"different revision", func(r *runtimeagent.SyncResult) { r.PolicyReceipt.CapabilityRevision++ }},
		{"unobserved config", func(r *runtimeagent.SyncResult) { r.ObservedConfigSeq-- }},
		{"requires restart", func(r *runtimeagent.SyncResult) { r.SecurityRestartRequired = true }},
		{"incorrect applied run", func(r *runtimeagent.SyncResult) { r.AppliedPolicyRunOpID = "other" }},
		{"different boot", func(r *runtimeagent.SyncResult) { r.OgInitBootEpoch = "other"; r.PolicyReceipt.BootEpoch = "other" }},
		{"different effective run", func(r *runtimeagent.SyncResult) { r.EffectiveRunOpID = "other"; r.PolicyReceipt.RunOpID = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, observed := result, next
			res.PolicyReceipt = &observed
			tc.change(&res)
			if validConfigurationResult(inst, st, cfg, res, 4) {
				t.Fatal("invalid cold receipt was accepted")
			}
		})
	}
}
