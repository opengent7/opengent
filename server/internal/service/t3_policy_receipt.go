package service

import (
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (v InstanceView) PolicyApplication() *PolicyApplicationView {
	return policyApplicationView(v.row)
}

func legacyMCPLimitations(names []string) []domain.MCPLimitation {
	var out []domain.MCPLimitation
	for _, name := range names {
		item := domain.MCPLimitation{Name: name, Reason: "runtime_upgrade_required"}
		if !domain.ValidT3MCPServerName(name) {
			item.Reason = "name_unsupported"
		}
		if item.Valid() {
			out = append(out, item)
		}
	}
	return out
}

func policyInputsRequireRestart(inst sqlc.AgentInstance) bool {
	return inst.CapabilityRestartRequiredAt.Valid || inst.ModelRestartRequiredAt.Valid
}

func policyInputsPending(inst sqlc.AgentInstance) bool {
	return policyInputsRequireRestart(inst) ||
		(inst.CapabilityDesiredRevision != 0 && inst.CapabilityDesiredRevision != inst.CapabilitySyncRevision)
}

func currentPolicyReceipt(inst sqlc.AgentInstance, r *domain.PolicyReceipt) bool {
	if r == nil || policyInputsPending(inst) || r.ProjectionVersion != domain.ManagedProjectionVersion ||
		r.PolicyGeneration <= 0 || r.PolicyGeneration != inst.PolicyGeneration ||
		r.ConfigSeq <= 0 || r.ConfigSeq != inst.T3MigrationConfigSeq ||
		!inst.RuntimeRunOpID.Valid || r.RunOpID == "" || strings.TrimSpace(r.RunOpID) != r.RunOpID || strings.HasPrefix(r.RunOpID, oginit.BootRunPrefix) ||
		r.RunOpID != inst.RuntimeRunOpID.String || r.RunOpID != inst.T3MigrationObservedRunOpID ||
		r.BootEpoch == "" || strings.TrimSpace(r.BootEpoch) != r.BootEpoch || r.BootEpoch != inst.T3MigrationBootEpoch ||
		r.CapabilityRevision < 0 || r.CapabilityRevision != inst.CapabilitySyncRevision ||
		len(r.NormalizedDigest) != 64 || strings.ToLower(r.NormalizedDigest) != r.NormalizedDigest ||
		slices.ContainsFunc(r.MCPLimitations, func(item domain.MCPLimitation) bool { return !item.Valid() }) {
		return false
	}
	_, err := hex.DecodeString(r.NormalizedDigest)
	return err == nil
}

func receiptView(r domain.PolicyReceipt) *PolicyApplicationView {
	r.RunOpID, r.BootEpoch = "", ""
	state := "loaded"
	if len(r.Failures) > 0 {
		state = "failed"
		failures := make([]string, 0, len(r.Failures))
		for _, reason := range r.Failures {
			switch reason {
			case "process_changed", "warm_load_failed", "start_failed", "capability_apply_failed", "projection_load_failed", "reload_failed":
				failures = append(failures, reason)
			default:
				failures = append(failures, "unknown")
			}
		}
		r.Failures = failures
	} else if !r.Loaded || r.Retryable {
		state = "pending"
	}
	return &PolicyApplicationView{State: state, PolicyReceipt: r}
}

func policyApplicationView(inst sqlc.AgentInstance) *PolicyApplicationView {
	if inst.PolicyRemotePending || inst.PolicyRestartRequiredAt.Valid || policyInputsPending(inst) ||
		(inst.DesiredManagedPolicyDigest != "" && inst.DesiredManagedPolicyDigest != inst.AppliedManagedPolicyDigest) {
		return &PolicyApplicationView{State: "pending"}
	}
	var receipt domain.PolicyReceipt
	if inst.State != string(domain.StateRunning) || json.Unmarshal(inst.PolicyReceipt, &receipt) != nil || !currentPolicyReceipt(inst, &receipt) || inst.PolicyReceiptSeq != receipt.ConfigSeq {
		return &PolicyApplicationView{State: "unknown"}
	}
	return receiptView(receipt)
}

func previewPolicyApplication(inst sqlc.AgentInstance, st *runtimeagent.StatusResponse, desired runtimeagent.Expanded) *PolicyApplicationView {
	stored := policyApplicationView(inst)
	if st == nil || !st.ManagedPolicy || !currentPolicyReceipt(inst, st.PolicyReceipt) {
		if stored.State == "pending" {
			return stored
		}
		return &PolicyApplicationView{State: "unknown"}
	}
	observed := receiptView(*st.PolicyReceipt)
	if observed.State != "loaded" {
		return observed
	}
	if stored.State != "loaded" || !st.Ready || !st.RuntimeRunning || !st.ConfigApplied || st.AppliedPolicyRunOpID != inst.RuntimeRunOpID.String ||
		desired.ManagedProjection == nil || desired.ManagedProjection.NormalizedDigest != observed.NormalizedDigest || stored.NormalizedDigest != observed.NormalizedDigest ||
		!slices.Equal(desired.ManagedProjection.MCPLimitations, observed.MCPLimitations) || !slices.Equal(stored.MCPLimitations, observed.MCPLimitations) ||
		desired.ManagedPolicyDigest() != inst.AppliedManagedPolicyDigest || st.ManagedPolicyDigest != inst.AppliedManagedPolicyDigest {
		return &PolicyApplicationView{State: "pending"}
	}
	return observed
}
