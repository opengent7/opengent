package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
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
		userIsolation := true
		if inst.TargetID.Valid && !inst.NodeID.Valid {
			if cfgRow, cfgErr := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: inst.TenantID, TargetID: inst.TargetID.String}); cfgErr == nil {
				if desc, ok := domain.LookupSandboxDriverDescriptor(cfgRow.Driver); ok {
					userIsolation = desc.UserIsolation && domain.TrackAllowsUserIsolation(desc.RuntimeTrack)
				}
			}
		}
		direct := userIsolation && status != nil && status.SecretInjectionReady && sec.AllowDirectModelKeys && !pool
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

type cachedRuntimeVersion struct {
	row   sqlc.RuntimeVersion
	found bool
}

type t3PolicyPlatformCache struct {
	loaded                 bool
	platformProviderPolicy domain.PlatformProviderPolicy
	agentPackageSettings   domain.AgentPackageSettings
	cliOverrides           []sqlc.RuntimeCliOverride
	agentDefs              []sqlc.AgentDefinition
	agentVersions          []sqlc.AgentVersion
	overrideBlocks         map[string]domain.AgentBuildBlocks
	poolTargetIDs          map[string]bool
	runtimeVersions        map[string]cachedRuntimeVersion
	runtimeVariants        map[string][]sqlc.RuntimeVersionVariant
	readyArtifacts         map[string]map[string][]sqlc.AgentArtifact
}

func (p *t3PolicyPlatformCache) ensureLoaded(ctx context.Context, q *sqlc.Queries) error {
	if p.loaded {
		return nil
	}
	platPol, err := loadPlatformProviderPolicy(ctx, q)
	if err != nil {
		return err
	}
	rawPkg, err := q.GetAgentPackageSettings(ctx)
	if err != nil {
		return err
	}
	pkgSettings, err := domain.ParseAgentPackageSettings(rawPkg)
	if err != nil {
		return err
	}
	overrides, err := q.ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return err
	}
	agents, err := q.ListAgentDefinitions(ctx)
	if err != nil {
		return err
	}
	versions, err := q.ListAllAgentVersions(ctx)
	if err != nil {
		return err
	}
	poolIDs, err := q.ListPoolTargetIDs(ctx)
	if err != nil {
		return err
	}
	poolSet := make(map[string]bool, len(poolIDs))
	for _, id := range poolIDs {
		poolSet[id] = true
	}
	p.platformProviderPolicy = platPol
	p.agentPackageSettings = pkgSettings
	p.cliOverrides = overrides
	p.agentDefs = agents
	p.agentVersions = versions
	p.overrideBlocks = applyOverrideBlocks(agents, versions, overrides)
	p.poolTargetIDs = poolSet
	p.runtimeVersions = map[string]cachedRuntimeVersion{}
	p.runtimeVariants = map[string][]sqlc.RuntimeVersionVariant{}
	p.readyArtifacts = map[string]map[string][]sqlc.AgentArtifact{}
	p.loaded = true
	return nil
}

func (p *t3PolicyPlatformCache) preloadRuntimeVersions(ctx context.Context, q *sqlc.Queries, ids []string) error {
	var missing []string
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := p.runtimeVersions[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	for _, id := range missing {
		p.runtimeVersions[id] = cachedRuntimeVersion{}
	}
	rows, err := q.ListRuntimeVersionsByIDs(ctx, missing)
	if err != nil {
		return err
	}
	for _, rv := range rows {
		p.runtimeVersions[rv.ID] = cachedRuntimeVersion{row: rv, found: true}
	}
	return nil
}

func (p *t3PolicyPlatformCache) preloadRuntimeVariants(ctx context.Context, q *sqlc.Queries, ids []string) error {
	var missing []string
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := p.runtimeVariants[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	for _, id := range missing {
		p.runtimeVariants[id] = nil
	}
	rows, err := q.ListRuntimeVersionVariantsByIDs(ctx, missing)
	if err != nil {
		return err
	}
	for _, v := range rows {
		p.runtimeVariants[v.RuntimeVersionID] = append(p.runtimeVariants[v.RuntimeVersionID], v)
	}
	return nil
}

func (p *t3PolicyPlatformCache) getRuntimeVariants(ctx context.Context, q *sqlc.Queries, rvID string) ([]sqlc.RuntimeVersionVariant, error) {
	if variants, ok := p.runtimeVariants[rvID]; ok {
		return variants, nil
	}
	if err := p.preloadRuntimeVariants(ctx, q, []string{rvID}); err != nil {
		return nil, err
	}
	return p.runtimeVariants[rvID], nil
}

func (p *t3PolicyPlatformCache) getReadyArtifacts(ctx context.Context, q *sqlc.Queries, platforms []string) (map[string][]sqlc.AgentArtifact, error) {
	keySlice := slices.Clone(platforms)
	slices.Sort(keySlice)
	key := strings.Join(keySlice, ",")
	if cached, ok := p.readyArtifacts[key]; ok {
		return cached, nil
	}
	ready, err := readyAgentArtifacts(ctx, q, p.agentDefs, p.agentVersions, platforms)
	if err != nil {
		return nil, err
	}
	p.readyArtifacts[key] = ready
	return ready, nil
}

type t3PolicyTenantCache struct {
	plat                  *t3PolicyPlatformCache
	tenantID              string
	sec                   domain.SecurityPolicy
	personal              []string
	providerState         tenantProviderState
	tenantPkgPolicy       domain.TenantAgentPackagePolicy
	deliveryCatalog       agentDeliveryCatalog
	mcpRows               []sqlc.McpServer
	mcpTenantModes        map[string]string
	mcpProjectModes       map[string]map[string]string
	mcpOverridesByInst    map[string]map[string]bool
	nodeArchByID          map[string]sqlc.ListNodeArchAndClusterByIDsRow
	targetTypeByID        map[string]string
	targetNodesByTargetID map[string][]sqlc.ListTargetNodesArchAndClusterByTargetsRow
	customImagesByID      map[string]sqlc.CustomImage
	retainedBasesCache    map[string][]sqlc.ListRetainedSandboxBasesRow

	gatewayRoutesLoaded  bool
	gatewayIndex         tenantGatewayRouteIndex
	projectGWDefaults    map[string]domain.ModelGatewayDefaultModels
	projectRoutesCache   map[string]instanceGatewayRoutes
	ephemeralLeaseByInst map[string]sqlc.ListEphemeralLeasesByInstancesRow
	evalTrialByID        map[string]sqlc.ListEvalTrialsByIDsRow
	distinctProjectIDs   []string
	ephemeralInstIDs     []string

	legacyProvidersLoaded bool
	legacyProviders       []sqlc.ListModelProvidersWithKeysRow
	legacyProviderModels  map[string][]adapter.Model
}

func newT3PolicyTenantCache(ctx context.Context, q *sqlc.Queries, tenantID string, rows []sqlc.AgentInstance, plat *t3PolicyPlatformCache) (*t3PolicyTenantCache, error) {
	if err := plat.ensureLoaded(ctx, q); err != nil {
		return nil, err
	}
	rawSec, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	sec, err := domain.ParseSecurityPolicy(rawSec)
	if err != nil {
		return nil, err
	}
	personal := domain.EffectivePersonalLoginDrivers(plat.platformProviderPolicy, sec.ProviderPolicySwitches)

	tpRows, err := q.ListTenantProviders(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]sqlc.TenantProvider, len(tpRows))
	for _, r := range tpRows {
		byKey[providerKey(r.Driver, r.AcpKey)] = r
	}
	taRows, err := q.ListTenantAgents(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	taByAgent := make(map[string]sqlc.TenantAgent, len(taRows))
	for _, ta := range taRows {
		taByAgent[ta.AgentID] = ta
	}
	var acpList []tenantACPState
	for _, a := range plat.agentDefs {
		if a.Kind != domain.AgentKindACP {
			continue
		}
		spec, err := ACPSpecOf(a)
		if err != nil {
			return nil, err
		}
		if spec == nil {
			continue
		}
		st := tenantACPState{agent: a, spec: *spec}
		tp, hasTP := byKey[providerKey(domain.ProviderDriverACPRegistry, a.Key)]
		ta, hasTA := taByAgent[a.ID]
		st.enabled, st.configured, st.updatedAt = resolveTenantACPEnablement(tp, hasTP, ta, hasTA)
		if hasTP {
			st.protocolOverride = tp.RouteProtocolOverride
			st.defaultModel = tp.DefaultModel
		}
		acpList = append(acpList, st)
	}
	provState := tenantProviderState{
		hasRows:   len(tpRows) > 0,
		byKey:     byKey,
		acpAgents: acpList,
	}

	rawTenantPkg, err := q.GetTenantAgentPackagePolicy(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	tenantPkgPolicy, err := domain.ParseTenantAgentPackagePolicy(rawTenantPkg)
	if err != nil {
		return nil, err
	}
	deliveryCatalog := agentDeliveryCatalog{
		agents:         plat.agentDefs,
		versions:       plat.agentVersions,
		byAgent:        taByAgent,
		overrideBlocks: plat.overrideBlocks,
	}

	var (
		instIDs          = make([]string, 0, len(rows))
		rtIDSet          = map[string]struct{}{}
		rtIDs            []string
		nodeIDSet        = map[string]struct{}{}
		nodeIDs          []string
		targetIDSet      = map[string]struct{}{}
		targetIDs        []string
		projectIDSet     = map[string]struct{}{}
		projectIDs       []string
		customImgIDSet   = map[string]struct{}{}
		customImgIDs     []string
		ephemeralInstIDs []string
	)
	for _, inst := range rows {
		instIDs = append(instIDs, inst.ID)
		if rtID := effectiveInstanceRuntimeVersionID(inst); rtID != "" {
			if _, ok := rtIDSet[rtID]; !ok {
				rtIDSet[rtID] = struct{}{}
				rtIDs = append(rtIDs, rtID)
			}
		}
		if inst.NodeID.Valid {
			if _, ok := nodeIDSet[inst.NodeID.String]; !ok {
				nodeIDSet[inst.NodeID.String] = struct{}{}
				nodeIDs = append(nodeIDs, inst.NodeID.String)
			}
		} else if inst.TargetID.Valid {
			if _, ok := targetIDSet[inst.TargetID.String]; !ok {
				targetIDSet[inst.TargetID.String] = struct{}{}
				targetIDs = append(targetIDs, inst.TargetID.String)
			}
		}
		if inst.ProjectID != "" {
			if _, ok := projectIDSet[inst.ProjectID]; !ok {
				projectIDSet[inst.ProjectID] = struct{}{}
				projectIDs = append(projectIDs, inst.ProjectID)
			}
		}
		if inst.CustomImageID.Valid && inst.CustomImageBuildID.Valid {
			if _, ok := customImgIDSet[inst.CustomImageID.String]; !ok {
				customImgIDSet[inst.CustomImageID.String] = struct{}{}
				customImgIDs = append(customImgIDs, inst.CustomImageID.String)
			}
		}
		if domain.IsEphemeral(inst.DataClass) {
			ephemeralInstIDs = append(ephemeralInstIDs, inst.ID)
		}
	}

	if err := plat.preloadRuntimeVersions(ctx, q, rtIDs); err != nil {
		return nil, err
	}
	var variantRTIDs []string
	seenVariantRT := map[string]struct{}{}
	for _, inst := range rows {
		rtID := effectiveInstanceRuntimeVersionID(inst)
		if rtID == "" {
			continue
		}
		rv, ok := plat.runtimeVersions[rtID]
		if !ok || !rv.found {
			continue
		}
		if inst.Image != rv.row.ImageRef || inst.SandboxImage.Valid || inst.CustomImageID.Valid || inst.CustomImageBuildID.Valid {
			if _, seen := seenVariantRT[rtID]; !seen {
				seenVariantRT[rtID] = struct{}{}
				variantRTIDs = append(variantRTIDs, rtID)
			}
		}
	}
	if err := plat.preloadRuntimeVariants(ctx, q, variantRTIDs); err != nil {
		return nil, err
	}

	nodeArchByID := make(map[string]sqlc.ListNodeArchAndClusterByIDsRow, len(nodeIDs))
	if len(nodeIDs) > 0 {
		nodeRows, err := q.ListNodeArchAndClusterByIDs(ctx, sqlc.ListNodeArchAndClusterByIDsParams{
			TenantID: tenantID,
			Ids:      nodeIDs,
		})
		if err != nil {
			return nil, err
		}
		for _, r := range nodeRows {
			nodeArchByID[r.ID] = r
		}
	}

	targetTypeByID := make(map[string]string, len(targetIDs))
	var nonSandboxTargetIDs []string
	if len(targetIDs) > 0 {
		tRows, err := q.ListTargetTypesByIDs(ctx, sqlc.ListTargetTypesByIDsParams{
			TenantID: tenantID,
			Ids:      targetIDs,
		})
		if err != nil {
			return nil, err
		}
		for _, r := range tRows {
			targetTypeByID[r.ID] = r.Type
			if r.Type != "sandbox" {
				nonSandboxTargetIDs = append(nonSandboxTargetIDs, r.ID)
			}
		}
	}

	targetNodesByTargetID := make(map[string][]sqlc.ListTargetNodesArchAndClusterByTargetsRow, len(nonSandboxTargetIDs))
	if len(nonSandboxTargetIDs) > 0 {
		tnRows, err := q.ListTargetNodesArchAndClusterByTargets(ctx, sqlc.ListTargetNodesArchAndClusterByTargetsParams{
			TenantID:  tenantID,
			TargetIds: nonSandboxTargetIDs,
		})
		if err != nil {
			return nil, err
		}
		for _, r := range tnRows {
			targetNodesByTargetID[r.TargetID] = append(targetNodesByTargetID[r.TargetID], r)
		}
	}

	customImagesByID := make(map[string]sqlc.CustomImage, len(customImgIDs))
	if len(customImgIDs) > 0 {
		imgRows, err := q.ListCustomImagesByIDs(ctx, sqlc.ListCustomImagesByIDsParams{
			TenantID: tenantID,
			Ids:      customImgIDs,
		})
		if err != nil {
			return nil, err
		}
		for _, img := range imgRows {
			customImagesByID[img.ID] = img
		}
	}

	mcpRows, err := q.ListMcpServers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	mcpTenantModes := map[string]string{}
	mcpProjectModes := map[string]map[string]string{}
	mcpOverridesByInst := map[string]map[string]bool{}
	if len(mcpRows) > 0 {
		assignRows, err := q.ListMCPCapabilityAssignmentsByTenant(ctx, tenantID)
		if err != nil {
			return nil, err
		}
		for _, r := range assignRows {
			key := capKey(r.CapabilityType, r.CapabilityID)
			if r.ProjectID == "" {
				mcpTenantModes[key] = r.Mode
			} else {
				pm := mcpProjectModes[r.ProjectID]
				if pm == nil {
					pm = map[string]string{}
					mcpProjectModes[r.ProjectID] = pm
				}
				pm[key] = r.Mode
			}
		}
		ovRows, err := q.ListInstanceMCPCapabilityOverridesByInstances(ctx, sqlc.ListInstanceMCPCapabilityOverridesByInstancesParams{
			TenantID:    tenantID,
			InstanceIds: instIDs,
		})
		if err != nil {
			return nil, err
		}
		for _, o := range ovRows {
			im := mcpOverridesByInst[o.InstanceID]
			if im == nil {
				im = map[string]bool{}
				mcpOverridesByInst[o.InstanceID] = im
			}
			im[capKey(o.CapabilityType, o.CapabilityID)] = o.Enabled
		}
	}

	return &t3PolicyTenantCache{
		plat:                  plat,
		tenantID:              tenantID,
		sec:                   sec,
		personal:              personal,
		providerState:         provState,
		tenantPkgPolicy:       tenantPkgPolicy,
		deliveryCatalog:       deliveryCatalog,
		mcpRows:               mcpRows,
		mcpTenantModes:        mcpTenantModes,
		mcpProjectModes:       mcpProjectModes,
		mcpOverridesByInst:    mcpOverridesByInst,
		nodeArchByID:          nodeArchByID,
		targetTypeByID:        targetTypeByID,
		targetNodesByTargetID: targetNodesByTargetID,
		customImagesByID:      customImagesByID,
		retainedBasesCache:    map[string][]sqlc.ListRetainedSandboxBasesRow{},
		distinctProjectIDs:    projectIDs,
		ephemeralInstIDs:      ephemeralInstIDs,
		projectRoutesCache:    map[string]instanceGatewayRoutes{},
		legacyProviderModels:  map[string][]adapter.Model{},
	}, nil
}

func (c *t3PolicyTenantCache) agentPackagePlatforms(inst sqlc.AgentInstance) []string {
	if inst.NodeID.Valid {
		node, ok := c.nodeArchByID[inst.NodeID.String]
		if !ok {
			return nil
		}
		return packagePlatformsForArches(lifecycle.CandidateArches(node.Arch, node.Cluster))
	}
	if !inst.TargetID.Valid {
		return agentartifact.Platforms
	}
	targetType, ok := c.targetTypeByID[inst.TargetID.String]
	if !ok {
		return nil
	}
	if targetType == "sandbox" {
		return packagePlatformsForArches([]string{domain.SandboxImageArch})
	}
	nodes := c.targetNodesByTargetID[inst.TargetID.String]
	var arches []string
	for _, node := range nodes {
		candidates := lifecycle.CandidateArches(node.Arch, node.Cluster)
		if len(candidates) == 0 {
			return agentartifact.Platforms
		}
		for _, arch := range candidates {
			if !slices.Contains(arches, arch) {
				arches = append(arches, arch)
			}
		}
	}
	if len(arches) == 0 {
		return agentartifact.Platforms
	}
	return packagePlatformsForArches(arches)
}

func (c *t3PolicyTenantCache) retainedSandboxBase(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rv sqlc.RuntimeVersion, platforms []string) (string, []string, error) {
	image := inst.SandboxImage.String
	if image == rv.ImageRef || domain.ValidateImageRef(image) != nil || !inst.SandboxRuntimeVersionID.Valid || inst.SandboxRuntimeVersionID.String == "" {
		return image, platforms, nil
	}
	key := inst.ProjectID + "\x00" + rv.ID + "\x00" + image
	bases, ok := c.retainedBasesCache[key]
	if !ok {
		var err error
		bases, err = q.ListRetainedSandboxBases(ctx, sqlc.ListRetainedSandboxBasesParams{
			TenantID: inst.TenantID, ProjectID: inst.ProjectID, RuntimeVersionID: rv.ID, ImageRef: image,
		})
		if err != nil {
			return "", nil, err
		}
		c.retainedBasesCache[key] = bases
	}
	if len(bases) == 0 {
		return image, platforms, nil
	}
	if len(bases) != 1 {
		return "", nil, nil
	}
	return customBaseForPlatform(bases[0].BaseImageRef, bases[0].Platform, platforms)
}

func (c *t3PolicyTenantCache) customImageBase(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, platforms []string, rv sqlc.RuntimeVersion) (string, []string, error) {
	if !inst.CustomImageID.Valid || !inst.CustomImageBuildID.Valid || len(platforms) == 0 {
		return "", nil, nil
	}
	img, ok := c.customImagesByID[inst.CustomImageID.String]
	if !ok {
		return "", nil, nil
	}
	if img.ProjectID.Valid && img.ProjectID.String != inst.ProjectID {
		return "", nil, nil
	}
	b, err := q.GetEnsureImageBuild(ctx, sqlc.GetEnsureImageBuildParams{
		TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String, CustomImageID: inst.CustomImageID.String, RuntimeVersionID: rv.ID,
		ImageRef: inst.Image, InstanceID: inst.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if b.CustomImageID != inst.CustomImageID.String || b.RuntimeVersionID != rv.ID || b.ImageRef != inst.Image ||
		(b.ProjectID.Valid && b.ProjectID.String != inst.ProjectID) || domain.ValidateImageRef(b.ImageRef) != nil {
		return "", nil, nil
	}
	return customBaseForPlatform(b.BaseImageRef, b.Platform, platforms)
}

func (c *t3PolicyTenantCache) agentRuntimeMetadata(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (sqlc.RuntimeVersion, []string, error) {
	id := effectiveInstanceRuntimeVersionID(inst)
	if id == "" {
		return sqlc.RuntimeVersion{}, nil, nil
	}
	cached, ok := c.plat.runtimeVersions[id]
	if !ok || !cached.found {
		return sqlc.RuntimeVersion{}, nil, nil
	}
	rv := cached.row
	if inst.TenantID == "" || rv.ID == "" {
		return rv, nil, nil
	}
	platforms := c.agentPackagePlatforms(inst)
	image := inst.Image
	retained := inst.SandboxImage.Valid && inst.SandboxImage.String != "" &&
		(inst.SandboxImage.String != inst.Image || rv.ID != inst.RuntimeVersionID)
	var err error
	if retained {
		image, platforms, err = c.retainedSandboxBase(ctx, q, inst, rv, platforms)
	} else if inst.CustomImageID.Valid || inst.CustomImageBuildID.Valid {
		image, platforms, err = c.customImageBase(ctx, q, inst, platforms, rv)
	}
	if err != nil {
		return rv, nil, err
	}
	if len(platforms) == 0 || image != rv.ImageRef || domain.ValidateImageRef(image) != nil {
		rv.InstalledClis, rv.InstalledClisKnown = nil, false
		if retained || image != "" || inst.TargetID.Valid || inst.NodeID.Valid || inst.CustomImageID.Valid || inst.CustomImageBuildID.Valid {
			rv.Features = nil
			if len(platforms) > 0 && domain.ValidateImageRef(image) == nil {
				variants, verr := c.plat.getRuntimeVariants(ctx, q, rv.ID)
				if verr != nil {
					return rv, nil, verr
				}
				if variant, matched := matchingAgentVariant(variants, image, platforms); matched {
					rv.InstalledClis, rv.InstalledClisKnown = variant.InstalledClis, true
					rv.Features = variant.Features
				}
			}
		}
	}
	if rv.Status == domain.RuntimeBlocked {
		blocked := sqlc.RuntimeVersion{ID: rv.ID, Version: rv.Version, Status: rv.Status}
		if domain.RuntimeSupportsProviderHotReload(rv.Features) {
			blocked.Features = []string{domain.RuntimeFeatureProviderHotReload}
		}
		return blocked, nil, nil
	}
	return rv, platforms, nil
}

func (c *t3PolicyTenantCache) ensureGatewayRoutesLoaded(ctx context.Context, q *sqlc.Queries) error {
	if c.gatewayRoutesLoaded {
		return nil
	}
	idx, err := loadTenantGatewayRouteIndex(ctx, q, c.tenantID)
	if err != nil {
		return err
	}
	c.gatewayIndex = idx
	c.projectGWDefaults = make(map[string]domain.ModelGatewayDefaultModels, len(c.distinctProjectIDs))
	if len(c.distinctProjectIDs) > 0 && len(idx.parsed) > 0 {
		rows, err := q.ListProjectModelGatewayDefaultsByIDs(ctx, sqlc.ListProjectModelGatewayDefaultsByIDsParams{
			TenantID: c.tenantID,
			Ids:      c.distinctProjectIDs,
		})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if parsed, derr := domain.ParseModelGatewayDefaultModels(r.ModelGatewayDefaults); derr == nil {
				c.projectGWDefaults[r.ID] = parsed
			}
		}
	}
	c.ephemeralLeaseByInst = map[string]sqlc.ListEphemeralLeasesByInstancesRow{}
	c.evalTrialByID = map[string]sqlc.ListEvalTrialsByIDsRow{}
	if len(c.ephemeralInstIDs) > 0 {
		leases, err := q.ListEphemeralLeasesByInstances(ctx, sqlc.ListEphemeralLeasesByInstancesParams{
			TenantID:    c.tenantID,
			InstanceIds: c.ephemeralInstIDs,
		})
		if err != nil {
			return err
		}
		var trialIDs []string
		seenTrials := map[string]struct{}{}
		for _, l := range leases {
			c.ephemeralLeaseByInst[l.InstanceID] = l
			if l.OwnerKind == domain.EphemeralOwnerAgentEval && l.OwnerRefID != "" {
				if _, ok := seenTrials[l.OwnerRefID]; !ok {
					seenTrials[l.OwnerRefID] = struct{}{}
					trialIDs = append(trialIDs, l.OwnerRefID)
				}
			}
		}
		if len(trialIDs) > 0 {
			trials, err := q.ListEvalTrialsByIDs(ctx, sqlc.ListEvalTrialsByIDsParams{
				TenantID: c.tenantID,
				Ids:      trialIDs,
			})
			if err != nil {
				return err
			}
			for _, t := range trials {
				c.evalTrialByID[t.ID] = t
			}
		}
	}
	c.gatewayRoutesLoaded = true
	return nil
}

func (c *t3PolicyTenantCache) projectGatewayRoutes(projectID string) instanceGatewayRoutes {
	if cached, ok := c.projectRoutesCache[projectID]; ok {
		return cached
	}
	out := instanceGatewayRoutes{Models: map[string][]adapter.Model{}, RouteGroupBySlug: map[string]string{}}
	if len(c.gatewayIndex.parsed) == 0 {
		c.projectRoutesCache[projectID] = out
		return out
	}
	for _, g := range c.gatewayIndex.parsed {
		if !domain.ProjectAllowed(g.row.AllowedProjectIds, projectID) {
			continue
		}
		served := false
		for _, proto := range instanceGatewayProtocols {
			client := wire.Protocol(proto)
			if !slices.ContainsFunc(g.members, func(m domain.RouteMember) bool {
				p, ok := c.gatewayIndex.providerByID[m.ProviderID]
				if !ok || !domain.ProjectAllowed(p.AllowedProjectIds, projectID) {
					return false
				}
				if _, hasURL := gatewayProtocolURL(p, m.Protocol); !hasURL {
					return false
				}
				up := wire.Protocol(m.Protocol)
				_, servedByCatalog := c.gatewayIndex.catalog.serves(m)
				return servedByCatalog && (up == client || translate.Supported(client, up))
			}) {
				continue
			}
			out.Models[proto] = append(out.Models[proto], adapter.Model{Slug: g.row.ModelSlug, Name: g.row.Name})
			served = true
		}
		if served {
			out.RouteGroupIDs = append(out.RouteGroupIDs, g.row.RouteGroupID)
			out.RouteGroupBySlug[g.row.ModelSlug] = g.row.RouteGroupID
		}
	}
	if len(out.Models) > 0 {
		reorderModelsByDefaults(out.Models, c.sec.ModelGatewayDefaultModels, c.projectGWDefaults[projectID])
	}
	c.projectRoutesCache[projectID] = out
	return out
}

func (c *t3PolicyTenantCache) instanceGatewayRoutes(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (instanceGatewayRoutes, error) {
	if err := c.ensureGatewayRoutesLoaded(ctx, q); err != nil {
		return instanceGatewayRoutes{}, err
	}
	routes := c.projectGatewayRoutes(inst.ProjectID)
	if !domain.IsEphemeral(inst.DataClass) {
		return routes, nil
	}
	lease, ok := c.ephemeralLeaseByInst[inst.ID]
	if !ok || lease.OwnerKind != domain.EphemeralOwnerAgentEval {
		return routes, nil
	}
	trial, ok := c.evalTrialByID[lease.OwnerRefID]
	if !ok {
		return routes, nil
	}
	return filterInstanceGatewayRoutesForEvalArm(routes, trial.RouteGroupID, trial.RequestedModel), nil
}

func (c *t3PolicyTenantCache) policyModelProviders(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, proxy, direct bool) ([]adapter.ModelProvider, error) {
	if !c.legacyProvidersLoaded {
		rows, err := q.ListModelProvidersWithKeys(ctx, c.tenantID)
		if err != nil {
			return nil, err
		}
		c.legacyProviders = rows
		c.legacyProvidersLoaded = true
	}
	var out []adapter.ModelProvider
	for _, r := range c.legacyProviders {
		if !domain.ProjectAllowed(r.AllowedProjectIds, inst.ProjectID) || !domain.ProjectAllowed(r.KeyAllowedProjectIds, inst.ProjectID) {
			continue
		}
		delivery := domain.ModelProviderDelivery(r.CredentialMode, proxy, direct)
		if delivery == domain.DeliverNone {
			continue
		}
		models, ok := c.legacyProviderModels[r.ID]
		if !ok {
			if err := json.Unmarshal(r.Models, &models); err != nil {
				return nil, err
			}
			c.legacyProviderModels[r.ID] = models
		}
		p := adapter.ModelProvider{ID: r.ID, Type: r.Type, Models: models}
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

func (c *t3PolicyTenantCache) projectPolicyMCPs(ctx context.Context, inst sqlc.AgentInstance, blockHighRiskStdio, gateway bool, caps *runtimeagent.Capabilities) error {
	if len(c.mcpRows) == 0 {
		return nil
	}
	projModes := c.mcpProjectModes[inst.ProjectID]
	modes := make(capModes, len(c.mcpTenantModes)+len(projModes))
	for k, v := range c.mcpTenantModes {
		modes[k] = domain.CapabilityModes{Tenant: v}
	}
	for k, v := range projModes {
		m := modes[k]
		m.Project = v
		modes[k] = m
	}
	items := resolveMCPCapabilities(c.mcpRows, inst.ProjectID, modes, c.mcpOverridesByInst[inst.ID])
	return projectSelectedMCPsWithRows(ctx, inst, items, c.mcpRows, blockHighRiskStdio, gateway, caps, nil)
}

func (c *t3PolicyTenantCache) filterObservedCLIs(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rt agentDeliveryRuntime, cfg *runtimeagent.ConfigRequest, packages *AgentPackageDelivery) error {
	settings := c.plat.agentPackageSettings
	tenant := c.tenantPkgPolicy
	source := domain.EffectiveAgentCLISource(settings, tenant)
	rows := c.plat.cliOverrides
	catalog := c.deliveryCatalog
	result := cliDeliveryResult{unavailable: map[string]bool{}}
	if rt.blocked {
		for _, def := range domain.ProviderCatalog() {
			if _, ok := domain.LookupCLIOverrideSpec(def.Driver); ok {
				result.unavailable[def.Driver] = true
			}
		}
		result.apply(cfg)
		return nil
	}
	replacements := map[string]string{}
	for _, row := range selectCLIOverrides(rows, rt, &catalog) {
		spec, _ := domain.LookupCLIOverrideSpec(row.Driver)
		replacements[spec.Key] = row.Version
	}
	if err := c.projectPlannedCLIs(ctx, q, inst, rt, catalog, settings, tenant, packages, replacements); err != nil {
		return err
	}
	if cfg.InstalledCLIs != nil {
		for key := range replacements {
			cfg.InstalledCLIs[key] = true
		}
	}
	if err := result.checkCLIInventory(catalog, rt, source, replacements); err != nil {
		return err
	}
	result.apply(cfg)
	return nil
}

func (c *t3PolicyTenantCache) projectPlannedCLIs(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rt agentDeliveryRuntime, catalog agentDeliveryCatalog, settings domain.AgentPackageSettings, tenant domain.TenantAgentPackagePolicy, packages *AgentPackageDelivery, replacements map[string]string) error {
	source := domain.EffectiveAgentCLISource(settings, tenant)
	if source == domain.AgentCLISourceImage {
		return nil
	}
	managed := source == domain.AgentCLISourceManaged
	var ready map[string][]sqlc.AgentArtifact
	if !managed {
		if packages == nil || domain.MemberVersionNotApplied(source, packages.objects != nil, rt.features, packages.targetType(ctx, inst)) != "" {
			return nil
		}
		var err error
		ready, err = c.plat.getReadyArtifacts(ctx, q, rt.platforms)
		if err != nil {
			return err
		}
	}
	prev := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
	member := domain.ParseMemberAgentVersions(inst.AgentVersions)
	allowChoice := tenant.MemberVersionChoice || domain.IsEphemeral(inst.DataClass)
	for _, a := range catalog.agents {
		if a.Kind != domain.AgentKindBuiltin || replacements[a.Key] != "" || (!managed && !slices.Contains(domain.AgentPackageAgents, a.Key)) {
			continue
		}
		plan, err := catalog.deliveryPlan(a, versionsForAgent(catalog.versions, a.ID), rt, ready, managed)
		if err != nil {
			return err
		}
		selected, recorded := agentVersionPreferences(member[a.Key], prev[a.Key], allowChoice)
		res, _ := plan.resolve(selected, recorded, managed || domain.EffectiveCompatibleFallback(settings, tenant))
		if res.Source == domain.VersionSourceVersion {
			replacements[a.Key] = res.Candidate.Version
		}
	}
	return nil
}

func (s *T3PolicyService) projectInstancePolicyCached(
	ctx context.Context,
	q *sqlc.Queries,
	inst sqlc.AgentInstance,
	effective domain.EffectiveT3Policy,
	policyJSON []byte,
	cache *t3PolicyTenantCache,
) (runtimeagent.Expanded, error) {
	if !effective.Runnable {
		return runtimeagent.Expanded{}, t3PolicyBlocked("policy_not_runnable", effective.Conflicts)
	}
	rv, platforms, err := cache.agentRuntimeMetadata(ctx, q, inst)
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	sec := cache.sec
	personal := cache.personal
	state := cache.providerState
	pool := inst.TargetID.Valid && cache.plat.poolTargetIDs[inst.TargetID.String]
	proxy := domain.RuntimeSupportsProviderHotReload(rv.Features)
	gateway, hot, mcpGateway := proxy, proxy, proxy
	source := domain.InstanceModelSourceFor(sec, s.gatewayEnabled, gateway)
	cfg := runtimeagent.ConfigRequest{
		ManagedPolicy:           true,
		TenantT3Policy:          policyJSON,
		InstalledCLIs:           policyInstalledCLIs(rv, nil),
		ModelGatewayOnly:        source != domain.ModelSourceProviders,
		ModelGatewayUnavailable: source == domain.ModelSourceNone,
		EntryModelEnv:           hot && source != domain.ModelSourceProviders,
	}
	if proxy {
		cfg.ModelBaseURL = domain.DefaultModelProxyBaseURL
	}
	if lifecycle.LegacyMCPRevocationPending(inst) {
		inst.PolicyGeneration = 0
	}
	if inst.T3MigrationConfigSeq > 0 && inst.T3MigrationObservedRunOpID != "" && inst.PolicyGeneration > 0 {
		cfg.PolicyGeneration, cfg.ConfigSeq, cfg.RunOpID = inst.PolicyGeneration, inst.T3MigrationConfigSeq, inst.T3MigrationObservedRunOpID
	}
	var routes instanceGatewayRoutes
	var protocols []string
	switch source {
	case domain.ModelSourceGateway:
		routes, err = cache.instanceGatewayRoutes(ctx, q, inst)
		protocols = routes.availableProtocols()
	case domain.ModelSourceProviders:
		cfg.ModelProviders, err = cache.policyModelProviders(ctx, q, inst, proxy, false)
		protocols = protocolsFromProviderTypes(TypesOf(cfg.ModelProviders))
	}
	if err != nil {
		return runtimeagent.Expanded{}, fmt.Errorf("project cached policy routes for %s: %w", inst.ID, err)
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
	caps := &runtimeagent.Capabilities{Revision: inst.CapabilitySyncRevision, ManagedOnly: sec.CapabilitiesManagedOnly()}
	if err := cache.projectPolicyMCPs(ctx, inst, sec.BlocksHighRiskStdioMCP(), mcpGateway, caps); err != nil {
		return runtimeagent.Expanded{}, err
	}
	rt, err := deliveryRuntimeFromMetadata(rv, platforms)
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	if err := cache.filterObservedCLIs(ctx, q, inst, rt, &cfg, s.agentPackages); err != nil {
		return runtimeagent.Expanded{}, err
	}
	cfg.Capabilities = caps
	return runtimeagent.Expand(cfg)
}
