package service

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func currentRuntimeObservation(ctx context.Context, inst sqlc.AgentInstance, read func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error)) *runtimeagent.StatusResponse {
	if read == nil || inst.State != string(domain.StateRunning) || !inst.RuntimeRunOpID.Valid || inst.T3MigrationBootEpoch == "" || inst.T3MigrationConfigSeq <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	st, err := read(ctx, inst)
	if err != nil || st.CredentialProxy == runtimeagent.CredentialProxyPending ||
		st.ObservedRunOpID == "" || st.DrainRunID != st.ObservedRunOpID ||
		st.ObservedRunOpID != inst.RuntimeRunOpID.String || st.ObservedRunOpID != inst.T3MigrationObservedRunOpID ||
		st.OgInitBootEpoch != inst.T3MigrationBootEpoch || st.ObservedConfigSeq != inst.T3MigrationConfigSeq ||
		st.CurrentProcessBootID != st.ObservedProcessBootID || st.CurrentProcessBootID < inst.T3MigrationMaxSeenBootID {
		return nil
	}
	return &st
}

func (s *T3PolicyService) ReconcileReadyPolicy(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, status runtimeagent.StatusResponse) (sqlc.AgentInstance, error) {
	effective, err := effectivePolicyForTenant(ctx, q, inst.TenantID)
	if err != nil {
		return inst, err
	}
	projection, err := s.projectInstancePolicy(ctx, q, inst, effective, &status)
	if err != nil {
		return inst, err
	}
	digest := projection.ManagedPolicyDigest()
	mismatch := digest != inst.AppliedManagedPolicyDigest
	if digest == inst.DesiredManagedPolicyDigest && inst.PolicyRestartRequiredAt.Valid == mismatch {
		return inst, nil
	}
	current, err := q.SetInstanceManagedPolicyState(ctx, sqlc.SetInstanceManagedPolicyStateParams{
		TenantID: inst.TenantID, ID: inst.ID, DesiredDigest: digest, AppliedDigest: inst.AppliedManagedPolicyDigest,
		MarkRestartRequired: mismatch, ClearRestartRequired: !mismatch,
	})
	if err != nil {
		return inst, err
	}
	err = s.audit.Record(ctx, q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle",
		Action: "reconcileInstancePolicyDigest", ResourceType: "instance", ResourceID: inst.ID,
		Params: map[string]any{"policy_generation": inst.PolicyGeneration, "config_seq": inst.T3MigrationConfigSeq, "restart_required": mismatch},
	})
	return current, err
}

func policyInstalledCLIs(rv sqlc.RuntimeVersion, status *runtimeagent.StatusResponse) map[string]bool {
	var versions map[string]string
	if len(rv.InstalledClis) > 0 && json.Unmarshal(rv.InstalledClis, &versions) != nil {
		versions = nil
	}
	known := versions != nil && (rv.InstalledClisKnown || len(versions) > 0)
	if status == nil {
		return runtimeagent.InstalledCLIs(versions, known, nil, nil)
	}
	if observed := status.Manifest.ImageCLIInventory(); observed != nil {
		versions, known = observed, true
	}
	return runtimeagent.InstalledCLIs(versions, known, status.CLIOverrides, status.AgentPackages)
}

func (s *T3PolicyService) projectInstancePolicy(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, effective domain.EffectiveT3Policy, status *runtimeagent.StatusResponse) (runtimeagent.Expanded, error) {
	if !effective.Runnable {
		return runtimeagent.Expanded{}, t3PolicyBlocked("policy_not_runnable", effective.Conflicts)
	}
	policy, err := json.Marshal(effective)
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	rv, platforms, err := agentRuntimeMetadata(ctx, q, inst, agentRuntimeRunning)
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	_, sec, personal, err := loadTenantEffectivePersonalLogin(ctx, q, inst.TenantID)
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	state, err := loadTenantProviderState(ctx, q, inst.TenantID)
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	pool, err := q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	proxy := domain.RuntimeSupportsProviderHotReload(rv.Features)
	gateway, hot, mcpGateway := proxy, proxy, proxy
	if status != nil {
		proxy = status.CredentialProxy == runtimeagent.CredentialProxyReady
		gateway, hot, mcpGateway = proxy && status.ModelGateway, proxy && status.ProviderHotReload, proxy && status.MCPGateway
	}
	source := domain.InstanceModelSourceFor(sec, s.gatewayEnabled, gateway)
	cfg := runtimeagent.ConfigRequest{
		ManagedPolicy:           true,
		TenantT3Policy:          policy,
		InstalledCLIs:           policyInstalledCLIs(rv, status),
		ModelGatewayOnly:        source != domain.ModelSourceProviders,
		ModelGatewayUnavailable: source == domain.ModelSourceNone,
		EntryModelEnv:           hot && source != domain.ModelSourceProviders,
	}
	if proxy {
		cfg.ModelBaseURL = domain.DefaultModelProxyBaseURL
	}
	if lifecycle.LegacyMCPRevocationPending(inst) && (status == nil || status.ManagedProjectionVersion == 0) {
		inst.PolicyGeneration = 0
	}
	if inst.T3MigrationConfigSeq > 0 && inst.T3MigrationObservedRunOpID != "" && inst.PolicyGeneration > 0 {
		cfg.PolicyGeneration, cfg.ConfigSeq, cfg.RunOpID = inst.PolicyGeneration, inst.T3MigrationConfigSeq, inst.T3MigrationObservedRunOpID
	}
	var routes instanceGatewayRoutes
	var protocols []string
	switch source {
	case domain.ModelSourceGateway:
		routes, err = listInstanceGatewayRoutes(ctx, q, inst)
		protocols = routes.availableProtocols()
	case domain.ModelSourceProviders:
		direct := status != nil && status.SecretInjectionReady && sec.AllowDirectModelKeys && !pool
		cfg.ModelProviders, err = policyModelProviders(ctx, q, inst, proxy, direct)
		protocols = protocolsFromProviderTypes(TypesOf(cfg.ModelProviders))
	}
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	pol := buildInstanceProviderPolicy(state, personal, protocols, pool)
	cfg.PersonalLoginDrivers = pol.personalLoginDrivers
	var allowed map[string]bool
	if pol.enforced {
		cfg.DriverPolicyEnforced = true
		cfg.DriverPolicies = pol.driverPolicies
		allowed = pol.neededProtocols
		needed := providerTypesFromProtocols(allowed)
		cfg.ModelProviders = slices.DeleteFunc(cfg.ModelProviders, func(p adapter.ModelProvider) bool { return !needed[p.Type] })
	}
	if source == domain.ModelSourceGateway {
		cfg.ModelProviders = routes.entriesForProtocols(allowed)
		for i := range cfg.ModelProviders {
			p := &cfg.ModelProviders[i]
			p.BaseURL = domain.DefaultModelProxyBaseURL + "/m/" + p.Gateway
			if p.Gateway != adapter.GatewayAnthropic {
				p.BaseURL += "/v1"
			}
			p.APIKey = "og-ph-placeholder"
		}
	}
	if status != nil && len(status.ACPAgents) > 0 && rv.Status != domain.RuntimeBlocked {
		candidates, err := tenantACPAgentsWithContext(ctx, q, inst.TenantID, runtimeVersionContextFromRow(rv), domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions))
		if err != nil {
			return runtimeagent.Expanded{}, err
		}
		providerTypes := TypesOf(cfg.ModelProviders)
		for _, candidate := range candidates {
			eligible, _ := candidate.delivery(rv.Features, providerTypes)
			if eligible && observedACPReady(candidate, status) {
				cfg.ACPAgents = append(cfg.ACPAgents, adapter.ACPAgent{Key: candidate.agent.Key, Version: candidate.version, ModelProviderType: candidate.spec.ModelProviderType, Wrapper: candidate.spec.Wrapper})
			}
		}
	}
	caps := &runtimeagent.Capabilities{Revision: inst.CapabilitySyncRevision, ManagedOnly: sec.CapabilitiesManagedOnly()}
	if err := projectPolicyMCPs(ctx, q, inst, sec.BlocksHighRiskStdioMCP(), mcpGateway, caps); err != nil {
		return runtimeagent.Expanded{}, err
	}
	rt, err := deliveryRuntimeFromMetadata(rv, platforms)
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	if err := filterObservedCLIs(ctx, q, inst, rt, &cfg, status, s.agentPackages); err != nil {
		return runtimeagent.Expanded{}, err
	}
	cfg.Capabilities = caps
	return runtimeagent.Expand(cfg)
}

func policyModelProviders(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, proxy, direct bool) ([]adapter.ModelProvider, error) {
	rows, err := q.ListModelProvidersWithKeys(ctx, inst.TenantID)
	if err != nil {
		return nil, err
	}
	var out []adapter.ModelProvider
	for _, r := range rows {
		if !domain.ProjectAllowed(r.AllowedProjectIds, inst.ProjectID) || !domain.ProjectAllowed(r.KeyAllowedProjectIds, inst.ProjectID) {
			continue
		}
		delivery := domain.ModelProviderDelivery(r.CredentialMode, proxy, direct)
		if delivery == domain.DeliverNone {
			continue
		}
		p := adapter.ModelProvider{ID: r.ID, Type: r.Type}
		if err := json.Unmarshal(r.Models, &p.Models); err != nil {
			return nil, err
		}
		if delivery == domain.DeliverSubstitute {
			p.Substitute = true
			p.BaseURL = domain.DefaultModelProxyBaseURL + "/p/" + r.ID
		} else if r.SecretID.Valid && !domain.BoundDestinationAllowsURL(r.KeyBoundDestination, domain.LegacyModelProviderEffectiveURL(r.Type, r.BaseUrl), false) {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func observedACPReady(candidate acpCandidate, status *runtimeagent.StatusResponse) bool {
	ready := false
	for _, st := range status.ACPAgents {
		if st.Key != candidate.agent.Key {
			continue
		}
		if ready || st.State != runtimeagent.ACPReady || !domain.IsAgentSemver(st.Version) || !domain.SameAgentBuildString(candidate.version, st.Version) {
			return false
		}
		ready = true
	}
	return ready
}
