package service

import (
	"bytes"
	"context"
	"reflect"
	"slices"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (s *InstanceService) canObserveAgentVersions(ctx context.Context, inst sqlc.AgentInstance, choice AgentVersionChoice) bool {
	id, ok := auth.FromContext(ctx)
	return s.conn.RuntimeStatus != nil && ok && id.UserID != "" && id.UserID == inst.OwnerID &&
		id.SessionID != "" && id.TokenID == "" && !id.IsServiceAccount() &&
		choice.MemberVersionChoice && len(choice.Agents) > 0 &&
		inst.State == string(domain.StateRunning) && inst.RuntimeRunOpID.Valid && inst.RuntimeRunOpID.String != "" &&
		inst.RuntimeRunOpID.String == inst.T3MigrationObservedRunOpID && inst.T3MigrationBootEpoch != "" && inst.T3MigrationConfigSeq > 0
}

func sameAgentObservation(before, after sqlc.AgentInstance, prior, current agentVersionChoiceSnapshot) bool {
	return samePolicyObservation(before, after) && before.SessionRevokeVersion == after.SessionRevokeVersion &&
		before.Revision == after.Revision && before.DesiredState == after.DesiredState && before.DataGeneration == after.DataGeneration &&
		before.DesiredManagedPolicyDigest == after.DesiredManagedPolicyDigest && before.AppliedManagedPolicyDigest == after.AppliedManagedPolicyDigest &&
		before.RuntimeVersionID == after.RuntimeVersionID && before.PendingRuntimeVersionID == after.PendingRuntimeVersionID &&
		before.Image == after.Image && before.SandboxImage == after.SandboxImage && before.SandboxRuntimeVersionID == after.SandboxRuntimeVersionID &&
		before.CustomImageID == after.CustomImageID && before.CustomImageBuildID == after.CustomImageBuildID &&
		bytes.Equal(before.PendingImage, after.PendingImage) && bytes.Equal(before.AgentVersions, after.AgentVersions) &&
		bytes.Equal(before.ResolvedAgentVersions, after.ResolvedAgentVersions) && reflect.DeepEqual(prior, current)
}

func applyAgentVersionObservation(status *runtimeagent.StatusResponse, choice *AgentVersionChoice, packageSource bool) {
	if status == nil || !status.ConfigApplied || !status.RuntimeRunning {
		return
	}
	for i := range choice.Agents {
		agent := &choice.Agents[i]
		var count int
		var version string
		var installed bool
		for _, pkg := range status.AgentPackages {
			if pkg.Key == agent.Key {
				count++
				if pkg.State == runtimeagent.AgentPackageReady || pkg.State == runtimeagent.AgentPackageMissing {
					version, installed = pkg.Version, pkg.State == runtimeagent.AgentPackageReady
				}
			}
		}
		if packageSource && count == 1 && slices.ContainsFunc(status.CLIOverrides, func(st runtimeagent.ACPAgentStatus) bool { return st.Key == agent.Key }) {
			count, version, installed = 0, "", false
		}
		for _, cli := range status.CLIOverrides {
			if cli.Key == agent.Key {
				count++
				if cli.State == runtimeagent.ACPReady || cli.State == runtimeagent.ACPInstallFailed {
					version, installed = cli.Version, cli.State == runtimeagent.ACPReady
				}
			}
		}
		if count == 1 && domain.ValidateVersion(version) == nil {
			agent.Delivered = version
			if installed {
				agent.Installed = version
			}
		}
	}
}
