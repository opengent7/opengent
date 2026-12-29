package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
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
	row           sqlc.RuntimeVersion
	found         bool
	imageRefValid bool
}

type t3PolicyPlatformCache struct {
	loaded                 bool
	platformProviderPolicy domain.PlatformProviderPolicy
	agentPackageSettings   domain.AgentPackageSettings
	cliOverrides           []sqlc.RuntimeCliOverride
	agentDefs              []sqlc.AgentDefinition
	agentVersions          []sqlc.AgentVersion
	versionsByAgent        map[string][]sqlc.AgentVersion
	blockedBuildsByAgent   map[string]domain.AgentBuildBlocks
	overrideBlocks         map[string]domain.AgentBuildBlocks
	poolTargetIDs          map[string]bool
	runtimeVersions        map[string]cachedRuntimeVersion
	runtimeVariants        map[string][]sqlc.RuntimeVersionVariant
	readyArtifacts         map[string]map[string][]sqlc.AgentArtifact
	validImageRefs         map[string]bool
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
	overrideBlocks := applyOverrideBlocks(agents, versions, overrides)
	versionsByAgent := make(map[string][]sqlc.AgentVersion, len(agents))
	for _, v := range versions {
		versionsByAgent[v.AgentID] = append(versionsByAgent[v.AgentID], v)
	}
	p.platformProviderPolicy = platPol
	p.agentPackageSettings = pkgSettings
	p.cliOverrides = overrides
	p.agentDefs = agents
	p.agentVersions = versions
	p.versionsByAgent = versionsByAgent
	p.blockedBuildsByAgent = map[string]domain.AgentBuildBlocks{}
	p.overrideBlocks = overrideBlocks
	p.poolTargetIDs = poolSet
	p.runtimeVersions = map[string]cachedRuntimeVersion{}
	p.runtimeVariants = map[string][]sqlc.RuntimeVersionVariant{}
	p.readyArtifacts = map[string]map[string][]sqlc.AgentArtifact{}
	p.validImageRefs = map[string]bool{}
	p.loaded = true
	return nil
}

func (p *t3PolicyPlatformCache) validateImageRef(image string) bool {
	if valid, ok := p.validImageRefs[image]; ok {
		return valid
	}
	valid := domain.ValidateImageRef(image) == nil
	p.validImageRefs[image] = valid
	return valid
}

func (p *t3PolicyPlatformCache) blockedBuildsForAgent(agentID string) domain.AgentBuildBlocks {
	if cached, ok := p.blockedBuildsByAgent[agentID]; ok {
		return cached
	}
	blocked := domain.BlockedAgentBuilds(buildAgentCandidates(p.versionsByAgent[agentID], ""))
	p.blockedBuildsByAgent[agentID] = blocked
	return blocked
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
		p.runtimeVersions[rv.ID] = cachedRuntimeVersion{
			row:           rv,
			found:         true,
			imageRefValid: p.validateImageRef(rv.ImageRef),
		}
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

const (
	rvMetaEmpty uint8 = iota
	rvMetaBase
	rvMetaStrippedKeepFeatures
	rvMetaStrippedNoFeatures
	rvMetaVariant
	rvMetaBlockedNoHotReload
	rvMetaBlockedHotReload
)

type resolvedRuntimeKey struct {
	rvID       string
	kind       uint8
	variantIdx int
	platforms  string
}

type ensureImageBuildKey struct {
	buildID       string
	customImageID string
	rvID          string
	imageRef      string
}

type cachedEnsureImageBuild struct {
	found bool
	build sqlc.CustomImageBuild
}

type cachedMCPRow struct {
	decoded          bool
	decodeErr        error
	cfg              domain.MCPConfig
	validT3Name      bool
	needsProjection  bool
	proxied          bool
	highRiskChecked  bool
	highRisk         bool
	enabledBuilt     bool
	enabledErr       error
	enabledPolicyMCP domain.ManagedPolicyMCP
	enabledPayload   runtimeagent.MCPPayload
}

func (m *cachedMCPRow) ensureDecoded(r sqlc.McpServer) error {
	if !m.decoded {
		m.decoded = true
		if err := json.Unmarshal(r.Config, &m.cfg); err != nil {
			m.decodeErr = errors.New("invalid managed MCP configuration")
			return m.decodeErr
		}
		m.validT3Name = domain.ValidT3MCPServerName(r.Name)
		m.needsProjection = mcpNeedsProjection(r.ApplicableAgents, m.cfg.DisabledTools)
		m.proxied = m.cfg.Remote.IsGatewayProxied()
	}
	return m.decodeErr
}

func (m *cachedMCPRow) isHighRisk(r sqlc.McpServer) bool {
	if !m.highRiskChecked {
		m.highRiskChecked = true
		m.highRisk = mcpStdioIsHighRisk(r, m.cfg)
	}
	return m.highRisk
}

func (m *cachedMCPRow) ensureEnabled(r sqlc.McpServer) error {
	if !m.enabledBuilt {
		m.enabledBuilt = true
		pol := domain.ManagedPolicyMCP{
			Name:    r.Name,
			Kind:    r.Kind,
			Enabled: true,
		}
		if m.cfg.Stdio != nil {
			pol.Command = m.cfg.Stdio.Command
			pol.Args = slices.Clone(m.cfg.Stdio.Args)
			if len(m.cfg.Stdio.Env) > 0 {
				pol.Env = make([]domain.ManagedPolicyMCPVar, 0, len(m.cfg.Stdio.Env))
				for _, v := range m.cfg.Stdio.Env {
					if v.SecretID != "" {
						pol.Env = append(pol.Env, domain.ManagedPolicyMCPVar{Name: v.Name, Value: "${" + v.Name + "}"})
					} else {
						if domain.IsCredentialMCPEnv(v.Name, v.Value) {
							m.enabledErr = errors.New("unsafe managed MCP environment")
							return m.enabledErr
						}
						pol.Env = append(pol.Env, domain.ManagedPolicyMCPVar{Name: v.Name, Value: v.Value})
					}
				}
			}
		}
		if m.cfg.Remote != nil {
			pol.Transport = m.cfg.Remote.Transport
			if m.proxied {
				pol.URL = domain.DefaultModelProxyBaseURL + "/mcp/" + r.ID
				pol.Headers = []domain.ManagedPolicyMCPVar{{Name: "Authorization", Value: "${" + domain.MCPGatewayAuthEnv + "}"}}
			} else {
				pol.URL = m.cfg.Remote.URL
				if len(m.cfg.Remote.Headers) > 0 {
					pol.Headers = make([]domain.ManagedPolicyMCPVar, 0, len(m.cfg.Remote.Headers))
					for _, h := range m.cfg.Remote.Headers {
						if h.SecretID != "" {
							pol.Headers = append(pol.Headers, domain.ManagedPolicyMCPVar{Name: h.Name, Value: "${" + domain.MCPHeaderEnvKey(r.Name, h.Name) + "}"})
						} else {
							if domain.IsCredentialMCPHeader(h.Name) || domain.IsCredentialMCPEnv("", h.Value) {
								m.enabledErr = errors.New("unsafe managed MCP header")
								return m.enabledErr
							}
							pol.Headers = append(pol.Headers, domain.ManagedPolicyMCPVar{Name: h.Name, Value: h.Value})
						}
					}
				}
			}
		}
		m.enabledPolicyMCP = pol
		m.enabledPayload = runtimeagent.MCPPayload{
			ID:            r.ID,
			TenantID:      r.TenantID,
			ProjectID:     r.ProjectID,
			Version:       r.ConfigVersion,
			Name:          r.Name,
			Kind:          r.Kind,
			Command:       pol.Command,
			Args:          pol.Args,
			Transport:     pol.Transport,
			URL:           pol.URL,
			GatewayProxy:  m.proxied,
			Agents:        r.ApplicableAgents,
			DisabledTools: slices.Clone(m.cfg.DisabledTools),
		}
	}
	return m.enabledErr
}

type projectMCPWinner struct {
	rowIdx         int
	capKey         string
	entry          domain.CapabilityEntry
	modes          domain.CapabilityModes
	defaultEnabled bool
	policySlot     int
}

type projectMCPPlan struct {
	winners           []projectMCPWinner
	uniquePolicyCount int
}

type mcpProjectProjKey struct {
	projectID          string
	legacyGen          bool
	blockHighRiskStdio bool
	gateway            bool
	managedOnly        bool
}

type cachedMCPProjection struct {
	policyMCPs            []domain.ManagedPolicyMCP
	mcp                   []runtimeagent.MCPPayload
	legacyUnsupportedMCPs []string
	skippedGatewayMCPs    []string
	err                   error
}

type cachedDeliveryPlan struct {
	plan agentDeliveryPlan
	err  error
}

type cachedInventoryNoReplace struct {
	unavailable bool
	unverified  *runtimeagent.AgentPackageSkip
	err         error
}

type cachedRuntimeBundle struct {
	rt                 agentDeliveryRuntime
	rtErr              error
	baseInstalledCLIs  map[string]bool
	baseOverridesBuilt bool
	baseOverrides      map[string]string
	managedPlans       map[string]cachedDeliveryPlan
	packagePlans       map[string]cachedDeliveryPlan
	noReplaceChecks    map[string]cachedInventoryNoReplace
}

type cliFilterKey struct {
	rvKey                 resolvedRuntimeKey
	pkgDeliveryApplied    bool
	allowMemberChoice     bool
	agentVersions         string
	resolvedAgentVersions string
}

type cachedCLIFilterResult struct {
	installedCLIs map[string]bool
	unavailable   map[string]bool
	unverified    []runtimeagent.AgentPackageSkip
}

type modelConfigKey struct {
	projectID          string
	source             domain.InstanceModelSource
	proxy              bool
	onPool             bool
	hasEvalFilter      bool
	evalRouteGroupID   string
	evalRequestedModel string
}

type cachedModelConfig struct {
	modelProviders       []adapter.ModelProvider
	personalLoginDrivers []string
	driverPolicyEnforced bool
	driverPolicies       []adapter.DriverPolicy
}

type policyDigestCohortKey struct {
	projectID             string
	rvKey                 resolvedRuntimeKey
	onPool                bool
	legacyMCPMode         bool
	hasManagedProjection  bool
	hasEvalFilter         bool
	evalRouteGroupID      string
	evalRequestedModel    string
	mcpOverrideKey        string
	pkgDeliveryApplied    bool
	allowMemberChoice     bool
	agentVersions         string
	resolvedAgentVersions string
}

type cachedPolicyDigestResult struct {
	managedPolicy json.RawMessage
	digest        string
}

type t3PolicyTenantCache struct {
	plat                  *t3PolicyPlatformCache
	tenantID              string
	sec                   domain.SecurityPolicy
	personal              []string
	providerState         tenantProviderState
	tenantPkgPolicy       domain.TenantAgentPackagePolicy
	cliSource             string
	deliveryCatalog       agentDeliveryCatalog
	mcpRows               []sqlc.McpServer
	decodedMCPs           []cachedMCPRow
	mcpTenantModes        map[string]string
	mcpProjectModes       map[string]map[string]string
	mcpOverridesByInst    map[string]map[string]bool
	projectMCPPlans       map[string]*projectMCPPlan
	mcpProjectProjCache   map[mcpProjectProjKey]cachedMCPProjection
	nodeArchByID          map[string]sqlc.ListNodeArchAndClusterByIDsRow
	nodePlatformsByID     map[string][]string
	targetTypeByID        map[string]string
	targetNodesByTargetID map[string][]sqlc.ListTargetNodesArchAndClusterByTargetsRow
	targetPlatformsByID   map[string][]string
	customImagesByID      map[string]sqlc.CustomImage
	ensureImageBuilds     map[ensureImageBuildKey]cachedEnsureImageBuild
	retainedBasesCache    map[string][]sqlc.ListRetainedSandboxBasesRow
	runtimeBundles        map[resolvedRuntimeKey]*cachedRuntimeBundle
	cliFilterCache        map[cliFilterKey]cachedCLIFilterResult
	modelConfigCache      map[modelConfigKey]cachedModelConfig

	cohortPolicyJSON     []byte
	cohortGatewayEnabled bool
	cohortPackages       *AgentPackageDelivery
	cohortHasPkgObjects  bool
	cohortResults        map[policyDigestCohortKey]cachedPolicyDigestResult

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
	nodePlatformsByID := make(map[string][]string, len(nodeIDs))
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
			nodePlatformsByID[r.ID] = packagePlatformsForArches(lifecycle.CandidateArches(r.Arch, r.Cluster))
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

	targetPlatformsByID := make(map[string][]string, len(targetTypeByID))
	sandboxPlatforms := packagePlatformsForArches([]string{domain.SandboxImageArch})
	for tid, targetType := range targetTypeByID {
		if targetType == "sandbox" {
			targetPlatformsByID[tid] = sandboxPlatforms
			continue
		}
		nodes := targetNodesByTargetID[tid]
		var arches []string
		wildcard := false
		for _, node := range nodes {
			candidates := lifecycle.CandidateArches(node.Arch, node.Cluster)
			if len(candidates) == 0 {
				wildcard = true
				break
			}
			for _, arch := range candidates {
				if !slices.Contains(arches, arch) {
					arches = append(arches, arch)
				}
			}
		}
		if wildcard || len(arches) == 0 {
			targetPlatformsByID[tid] = agentartifact.Platforms
		} else {
			targetPlatformsByID[tid] = packagePlatformsForArches(arches)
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
		cliSource:             domain.EffectiveAgentCLISource(plat.agentPackageSettings, tenantPkgPolicy),
		deliveryCatalog:       deliveryCatalog,
		mcpRows:               mcpRows,
		decodedMCPs:           make([]cachedMCPRow, len(mcpRows)),
		mcpTenantModes:        mcpTenantModes,
		mcpProjectModes:       mcpProjectModes,
		mcpOverridesByInst:    mcpOverridesByInst,
		projectMCPPlans:       map[string]*projectMCPPlan{},
		mcpProjectProjCache:   map[mcpProjectProjKey]cachedMCPProjection{},
		nodeArchByID:          nodeArchByID,
		nodePlatformsByID:     nodePlatformsByID,
		targetTypeByID:        targetTypeByID,
		targetNodesByTargetID: targetNodesByTargetID,
		targetPlatformsByID:   targetPlatformsByID,
		customImagesByID:      customImagesByID,
		ensureImageBuilds:     map[ensureImageBuildKey]cachedEnsureImageBuild{},
		retainedBasesCache:    map[string][]sqlc.ListRetainedSandboxBasesRow{},
		runtimeBundles:        map[resolvedRuntimeKey]*cachedRuntimeBundle{},
		cliFilterCache:        map[cliFilterKey]cachedCLIFilterResult{},
		modelConfigCache:      map[modelConfigKey]cachedModelConfig{},
		distinctProjectIDs:    projectIDs,
		ephemeralInstIDs:      ephemeralInstIDs,
		projectRoutesCache:    map[string]instanceGatewayRoutes{},
		legacyProviderModels:  map[string][]adapter.Model{},
	}, nil
}

func (c *t3PolicyTenantCache) agentPackagePlatforms(inst sqlc.AgentInstance) []string {
	if inst.NodeID.Valid {
		platforms, ok := c.nodePlatformsByID[inst.NodeID.String]
		if !ok {
			return nil
		}
		return platforms
	}
	if !inst.TargetID.Valid {
		return agentartifact.Platforms
	}
	platforms, ok := c.targetPlatformsByID[inst.TargetID.String]
	if !ok {
		return nil
	}
	return platforms
}

func platformsKey(platforms []string) string {
	switch len(platforms) {
	case 0:
		return ""
	case 1:
		return platforms[0]
	case 2:
		if platforms[0] == "linux-x64" && platforms[1] == "linux-arm64" {
			return "linux-x64,linux-arm64"
		}
		if platforms[0] == "linux-arm64" && platforms[1] == "linux-x64" {
			return "linux-arm64,linux-x64"
		}
	}
	return strings.Join(platforms, ",")
}

func matchingAgentVariantIdx(variants []sqlc.RuntimeVersionVariant, image string, platforms []string) (int, bool) {
	if len(platforms) == 0 {
		return -1, false
	}
	matchIdx := -1
	covered := make([]bool, len(platforms))
	coveredCount := 0
	for i, v := range variants {
		platform := agentArtifactPlatform(v.Platform)
		if v.ImageRef != image || !slices.Contains(platforms, platform) {
			continue
		}
		if matchIdx >= 0 && (!bytes.Equal(variants[matchIdx].InstalledClis, v.InstalledClis) || !slices.Equal(variants[matchIdx].Features, v.Features)) {
			return -1, false
		}
		matchIdx = i
		for j, p := range platforms {
			if p == platform && !covered[j] {
				covered[j] = true
				coveredCount++
			}
		}
	}
	return matchIdx, coveredCount == len(platforms)
}

func (c *t3PolicyTenantCache) retainedSandboxBase(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rv sqlc.RuntimeVersion, platforms []string) (string, []string, error) {
	image := inst.SandboxImage.String
	if image == rv.ImageRef || !c.plat.validateImageRef(image) || !inst.SandboxRuntimeVersionID.Valid || inst.SandboxRuntimeVersionID.String == "" {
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
	key := ensureImageBuildKey{
		buildID:       inst.CustomImageBuildID.String,
		customImageID: inst.CustomImageID.String,
		rvID:          rv.ID,
		imageRef:      inst.Image,
	}
	var b sqlc.CustomImageBuild
	cached, hit := c.ensureImageBuilds[key]
	switch {
	case hit && cached.found:
		b = cached.build
	case hit && !cached.found && inst.DataClass == domain.DataClassDurable:
		return "", nil, nil
	default:
		var err error
		b, err = q.GetEnsureImageBuild(ctx, sqlc.GetEnsureImageBuildParams{
			TenantID: inst.TenantID, ID: key.buildID, CustomImageID: key.customImageID, RuntimeVersionID: key.rvID,
			ImageRef: key.imageRef, InstanceID: inst.ID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			if inst.DataClass == domain.DataClassDurable {
				c.ensureImageBuilds[key] = cachedEnsureImageBuild{found: false}
			}
			return "", nil, nil
		}
		if err != nil {
			return "", nil, err
		}
		if b.Status != domain.BuildVerifying {
			c.ensureImageBuilds[key] = cachedEnsureImageBuild{found: true, build: b}
		}
	}
	if b.CustomImageID != inst.CustomImageID.String || b.RuntimeVersionID != rv.ID || b.ImageRef != inst.Image ||
		(b.ProjectID.Valid && b.ProjectID.String != inst.ProjectID) || !c.plat.validateImageRef(b.ImageRef) {
		return "", nil, nil
	}
	return customBaseForPlatform(b.BaseImageRef, b.Platform, platforms)
}

func (c *t3PolicyTenantCache) agentRuntimeMetadata(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (sqlc.RuntimeVersion, []string, resolvedRuntimeKey, error) {
	id := effectiveInstanceRuntimeVersionID(inst)
	if id == "" {
		return sqlc.RuntimeVersion{}, nil, resolvedRuntimeKey{kind: rvMetaEmpty}, nil
	}
	cached, ok := c.plat.runtimeVersions[id]
	if !ok || !cached.found {
		return sqlc.RuntimeVersion{}, nil, resolvedRuntimeKey{kind: rvMetaEmpty}, nil
	}
	rv := cached.row
	if inst.TenantID == "" || rv.ID == "" {
		return rv, nil, resolvedRuntimeKey{rvID: rv.ID, kind: rvMetaBase}, nil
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
		return rv, nil, resolvedRuntimeKey{}, err
	}
	kind := rvMetaBase
	variantIdx := 0
	imageMatchesBase := image == rv.ImageRef && cached.imageRefValid
	if len(platforms) == 0 || !imageMatchesBase {
		rv.InstalledClis, rv.InstalledClisKnown = nil, false
		if retained || image != "" || inst.TargetID.Valid || inst.NodeID.Valid || inst.CustomImageID.Valid || inst.CustomImageBuildID.Valid {
			rv.Features = nil
			kind = rvMetaStrippedNoFeatures
			if len(platforms) > 0 && c.plat.validateImageRef(image) {
				variants, verr := c.plat.getRuntimeVariants(ctx, q, rv.ID)
				if verr != nil {
					return rv, nil, resolvedRuntimeKey{}, verr
				}
				if idx, matched := matchingAgentVariantIdx(variants, image, platforms); matched {
					variant := variants[idx]
					rv.InstalledClis, rv.InstalledClisKnown = variant.InstalledClis, true
					rv.Features = variant.Features
					kind = rvMetaVariant
					variantIdx = idx
				}
			}
		} else {
			kind = rvMetaStrippedKeepFeatures
		}
	}
	if rv.Status == domain.RuntimeBlocked {
		blocked := sqlc.RuntimeVersion{ID: rv.ID, Version: rv.Version, Status: rv.Status}
		if domain.RuntimeSupportsProviderHotReload(rv.Features) {
			blocked.Features = []string{domain.RuntimeFeatureProviderHotReload}
			return blocked, nil, resolvedRuntimeKey{rvID: rv.ID, kind: rvMetaBlockedHotReload}, nil
		}
		return blocked, nil, resolvedRuntimeKey{rvID: rv.ID, kind: rvMetaBlockedNoHotReload}, nil
	}
	return rv, platforms, resolvedRuntimeKey{
		rvID:       rv.ID,
		kind:       kind,
		variantIdx: variantIdx,
		platforms:  platformsKey(platforms),
	}, nil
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

func (c *t3PolicyTenantCache) getProjectMCPPlan(projectID string) *projectMCPPlan {
	if plan, ok := c.projectMCPPlans[projectID]; ok {
		return plan
	}
	projModes := c.mcpProjectModes[projectID]
	modes := make(capModes, len(c.mcpTenantModes)+len(projModes))
	for k, v := range c.mcpTenantModes {
		modes[k] = domain.CapabilityModes{Tenant: v}
	}
	for k, v := range projModes {
		m := modes[k]
		m.Project = v
		modes[k] = m
	}
	items := resolveMCPCapabilities(c.mcpRows, projectID, modes, nil)
	visibleMCPs := make(map[string]InstanceCapability, len(items))
	for _, it := range items {
		if it.Type == domain.CapabilityMCP {
			visibleMCPs[it.ID] = it
		}
	}
	plan := &projectMCPPlan{}
	if len(visibleMCPs) == 0 {
		c.projectMCPPlans[projectID] = plan
		return plan
	}
	winners := winningCapabilityIDs(items, domain.CapabilityMCP)
	plan.winners = make([]projectMCPWinner, 0, len(winners))
	uniqueKeys := make([]string, 0, len(winners))
	seenPolicyKey := make(map[string]struct{}, len(winners))
	winnerPolicyKeys := make([]string, 0, len(winners))
	for idx, r := range c.mcpRows {
		lowerName := strings.ToLower(strings.TrimSpace(r.Name))
		it, ok := visibleMCPs[r.ID]
		if !ok || winners[lowerName] != r.ID {
			continue
		}
		key := capKey(domain.CapabilityMCP, r.ID)
		entry := domain.CapabilityEntry{
			Type:      domain.CapabilityMCP,
			Scope:     r.Scope,
			ProjectID: r.ProjectID,
			Status:    r.Status,
			Published: true,
		}
		plan.winners = append(plan.winners, projectMCPWinner{
			rowIdx:         idx,
			capKey:         key,
			entry:          entry,
			modes:          modes[key],
			defaultEnabled: it.Enabled,
			policySlot:     -1,
		})
		if lowerName != "" {
			if _, exists := seenPolicyKey[lowerName]; !exists {
				seenPolicyKey[lowerName] = struct{}{}
				uniqueKeys = append(uniqueKeys, lowerName)
				winnerPolicyKeys = append(winnerPolicyKeys, lowerName)
				continue
			}
		}
		winnerPolicyKeys = append(winnerPolicyKeys, "")
	}
	sort.Strings(uniqueKeys)
	slotByKey := make(map[string]int, len(uniqueKeys))
	for i, k := range uniqueKeys {
		slotByKey[k] = i
	}
	for i, k := range winnerPolicyKeys {
		if k != "" {
			plan.winners[i].policySlot = slotByKey[k]
		}
	}
	plan.uniquePolicyCount = len(uniqueKeys)
	c.projectMCPPlans[projectID] = plan
	return plan
}

func (c *t3PolicyTenantCache) mcpOverrideKey(inst sqlc.AgentInstance) string {
	if len(c.mcpRows) == 0 {
		return ""
	}
	overrides := c.mcpOverridesByInst[inst.ID]
	if len(overrides) == 0 {
		return ""
	}
	plan := c.getProjectMCPPlan(inst.ProjectID)
	if len(plan.winners) == 0 {
		return ""
	}
	var buf []byte
	for i, w := range plan.winners {
		enabled := w.defaultEnabled
		if v, ok := overrides[w.capKey]; ok {
			enabled = domain.InstanceEnabled(w.entry, inst.ProjectID, w.modes, &v)
		}
		if buf == nil && enabled != w.defaultEnabled {
			buf = make([]byte, len(plan.winners))
			for j := 0; j < i; j++ {
				if plan.winners[j].defaultEnabled {
					buf[j] = '1'
				} else {
					buf[j] = '0'
				}
			}
		}
		if buf != nil {
			if enabled {
				buf[i] = '1'
			} else {
				buf[i] = '0'
			}
		}
	}
	if buf == nil {
		return ""
	}
	return string(buf)
}

func (c *t3PolicyTenantCache) computeMCPProjection(projectID string, overrides map[string]bool, legacyGen, blockHighRiskStdio, gateway, managedOnly bool) cachedMCPProjection {
	plan := c.getProjectMCPPlan(projectID)
	if len(plan.winners) == 0 {
		return cachedMCPProjection{}
	}
	var policyMCPs []domain.ManagedPolicyMCP
	if plan.uniquePolicyCount > 0 {
		policyMCPs = make([]domain.ManagedPolicyMCP, plan.uniquePolicyCount)
	}
	var (
		mcpPayloads       []runtimeagent.MCPPayload
		legacyUnsupported []string
		skippedGateway    []string
	)
	for _, w := range plan.winners {
		r := c.mcpRows[w.rowIdx]
		decoded := &c.decodedMCPs[w.rowIdx]
		if err := decoded.ensureDecoded(r); err != nil {
			return cachedMCPProjection{err: err}
		}
		enabled := w.defaultEnabled
		if len(overrides) > 0 {
			if v, ok := overrides[w.capKey]; ok {
				enabled = domain.InstanceEnabled(w.entry, projectID, w.modes, &v)
			}
		}
		if r.Kind == "stdio" && enabled {
			if decoded.isHighRisk(r) && blockHighRiskStdio {
				enabled = false
			}
		}
		if legacyGen && (decoded.needsProjection || !decoded.validT3Name) {
			if enabled {
				legacyUnsupported = append(legacyUnsupported, r.Name)
			}
			enabled = false
		}
		if enabled && decoded.proxied && !gateway {
			skippedGateway = append(skippedGateway, r.Name)
			if legacyGen {
				enabled = false
			}
		}
		if !enabled {
			if w.policySlot >= 0 {
				m := domain.ManagedPolicyMCP{
					Name:    r.Name,
					Kind:    r.Kind,
					Enabled: false,
				}
				if legacyGen && !managedOnly {
					// external: Legacy T3 requires a transport for a per-name lock. Never expose the disabled server's real configuration.
					m.Kind, m.Command = "stdio", "/bin/false"
				}
				policyMCPs[w.policySlot] = m
			}
			continue
		}
		if err := decoded.ensureEnabled(r); err != nil {
			return cachedMCPProjection{err: err}
		}
		if w.policySlot >= 0 {
			policyMCPs[w.policySlot] = decoded.enabledPolicyMCP
		}
		if !decoded.validT3Name || (decoded.proxied && !gateway) {
			continue
		}
		mcpPayloads = append(mcpPayloads, decoded.enabledPayload)
	}
	slices.Sort(legacyUnsupported)
	return cachedMCPProjection{
		policyMCPs:            policyMCPs,
		mcp:                   mcpPayloads,
		legacyUnsupportedMCPs: legacyUnsupported,
		skippedGatewayMCPs:    skippedGateway,
	}
}

func (c *t3PolicyTenantCache) projectPolicyMCPs(inst sqlc.AgentInstance, legacyGen, blockHighRiskStdio, gateway bool, caps *runtimeagent.Capabilities) error {
	if len(c.mcpRows) == 0 {
		return nil
	}
	overrides := c.mcpOverridesByInst[inst.ID]
	var proj cachedMCPProjection
	if len(overrides) == 0 {
		key := mcpProjectProjKey{
			projectID:          inst.ProjectID,
			legacyGen:          legacyGen,
			blockHighRiskStdio: blockHighRiskStdio,
			gateway:            gateway,
			managedOnly:        caps.ManagedOnly,
		}
		var ok bool
		proj, ok = c.mcpProjectProjCache[key]
		if !ok {
			proj = c.computeMCPProjection(inst.ProjectID, nil, legacyGen, blockHighRiskStdio, gateway, caps.ManagedOnly)
			c.mcpProjectProjCache[key] = proj
		}
	} else {
		proj = c.computeMCPProjection(inst.ProjectID, overrides, legacyGen, blockHighRiskStdio, gateway, caps.ManagedOnly)
	}
	if proj.err != nil {
		return proj.err
	}
	caps.PolicyMCPs = proj.policyMCPs
	caps.MCP = proj.mcp
	caps.LegacyUnsupportedMCPs = proj.legacyUnsupportedMCPs
	caps.SkippedGatewayMCPs = proj.skippedGatewayMCPs
	return nil
}

func (c *t3PolicyTenantCache) getRuntimeBundle(rv sqlc.RuntimeVersion, platforms []string, rvKey resolvedRuntimeKey) *cachedRuntimeBundle {
	if b, ok := c.runtimeBundles[rvKey]; ok {
		return b
	}
	rt, rtErr := deliveryRuntimeFromMetadata(rv, platforms)
	b := &cachedRuntimeBundle{
		rt:                rt,
		rtErr:             rtErr,
		baseInstalledCLIs: policyInstalledCLIs(rv, nil),
		managedPlans:      map[string]cachedDeliveryPlan{},
		packagePlans:      map[string]cachedDeliveryPlan{},
		noReplaceChecks:   map[string]cachedInventoryNoReplace{},
	}
	c.runtimeBundles[rvKey] = b
	return b
}

func (b *cachedRuntimeBundle) getBaseOverrides(c *t3PolicyTenantCache) map[string]string {
	if !b.baseOverridesBuilt {
		b.baseOverridesBuilt = true
		selected := selectCLIOverrides(c.plat.cliOverrides, b.rt, &c.deliveryCatalog)
		if len(selected) > 0 {
			b.baseOverrides = make(map[string]string, len(selected))
			for _, row := range selected {
				spec, _ := domain.LookupCLIOverrideSpec(row.Driver)
				b.baseOverrides[spec.Key] = row.Version
			}
		}
	}
	return b.baseOverrides
}

func (b *cachedRuntimeBundle) getDeliveryPlan(ctx context.Context, q *sqlc.Queries, c *t3PolicyTenantCache, a sqlc.AgentDefinition, managed bool) (agentDeliveryPlan, error) {
	if managed {
		if cached, ok := b.managedPlans[a.ID]; ok {
			return cached.plan, cached.err
		}
		plan, err := c.deliveryCatalog.deliveryPlan(a, c.plat.versionsByAgent[a.ID], b.rt, nil, true)
		b.managedPlans[a.ID] = cachedDeliveryPlan{plan: plan, err: err}
		return plan, err
	}
	if cached, ok := b.packagePlans[a.ID]; ok {
		return cached.plan, cached.err
	}
	ready, err := c.plat.getReadyArtifacts(ctx, q, b.rt.platforms)
	if err != nil {
		return agentDeliveryPlan{}, err
	}
	plan, err := c.deliveryCatalog.deliveryPlan(a, c.plat.versionsByAgent[a.ID], b.rt, ready, false)
	b.packagePlans[a.ID] = cachedDeliveryPlan{plan: plan, err: err}
	return plan, err
}

func (b *cachedRuntimeBundle) getNoReplaceCheck(ctx context.Context, q *sqlc.Queries, c *t3PolicyTenantCache, a sqlc.AgentDefinition, source string) cachedInventoryNoReplace {
	if cached, ok := b.noReplaceChecks[a.ID]; ok {
		return cached
	}
	var res cachedInventoryNoReplace
	image := b.rt.installedCLIs[a.Key]
	if source == domain.AgentCLISourceImage {
		blocked := c.plat.blockedBuildsForAgent(a.ID)
		overrides := c.deliveryCatalog.overrideBlocks[a.ID]
		if image == "" {
			if b.rt.inventoryKnown {
				res.unavailable = true
			} else if len(overrides) > 0 || len(blocked) > 0 {
				res.unavailable = true
				skip := runtimeagent.AgentPackageSkip{Key: a.Key, Reason: lifecycle.WarningImageCLIUnverified}
				res.unverified = &skip
			}
		} else if overrides.Contains(image) || blocked.Contains(image) {
			res.unavailable = true
		}
		b.noReplaceChecks[a.ID] = res
		return res
	}
	plan, err := b.getDeliveryPlan(ctx, q, c, a, true)
	if err != nil {
		res.err = err
		b.noReplaceChecks[a.ID] = res
		return res
	}
	plan.input.MemberVersion = image
	resolved := domain.ResolveAgentVersion(plan.input)
	if resolved.Source != domain.VersionSourceImage {
		res.unavailable = true
	}
	b.noReplaceChecks[a.ID] = res
	return res
}

func (c *t3PolicyTenantCache) filterObservedCLIsCached(
	ctx context.Context,
	q *sqlc.Queries,
	bundle *cachedRuntimeBundle,
	fKey cliFilterKey,
	cfg *runtimeagent.ConfigRequest,
) error {
	if cached, ok := c.cliFilterCache[fKey]; ok {
		cfg.InstalledCLIs = cached.installedCLIs
		cliDeliveryResult{unavailable: cached.unavailable, unverified: cached.unverified}.apply(cfg)
		return nil
	}
	rt := bundle.rt
	settings := c.plat.agentPackageSettings
	tenant := c.tenantPkgPolicy
	source := c.cliSource
	catalog := c.deliveryCatalog
	result := cliDeliveryResult{unavailable: map[string]bool{}}
	if rt.blocked {
		for _, def := range domain.ProviderCatalog() {
			if _, ok := domain.LookupCLIOverrideSpec(def.Driver); ok {
				result.unavailable[def.Driver] = true
			}
		}
		out := cachedCLIFilterResult{
			installedCLIs: bundle.baseInstalledCLIs,
			unavailable:   result.unavailable,
		}
		c.cliFilterCache[fKey] = out
		cfg.InstalledCLIs = out.installedCLIs
		result.apply(cfg)
		return nil
	}
	baseOverrides := bundle.getBaseOverrides(c)
	replacements := make(map[string]string, len(baseOverrides)+len(catalog.agents))
	maps.Copy(replacements, baseOverrides)
	if source != domain.AgentCLISourceImage {
		managed := source == domain.AgentCLISourceManaged
		if managed || fKey.pkgDeliveryApplied {
			if !managed {
				if _, err := c.plat.getReadyArtifacts(ctx, q, rt.platforms); err != nil {
					return err
				}
			}
			var prev, member map[string]string
			if fKey.resolvedAgentVersions != "" {
				prev = domain.ParseMemberAgentVersions([]byte(fKey.resolvedAgentVersions))
			}
			if fKey.agentVersions != "" {
				member = domain.ParseMemberAgentVersions([]byte(fKey.agentVersions))
			}
			fallback := managed || domain.EffectiveCompatibleFallback(settings, tenant)
			for _, a := range catalog.agents {
				if a.Kind != domain.AgentKindBuiltin || replacements[a.Key] != "" || (!managed && !slices.Contains(domain.AgentPackageAgents, a.Key)) {
					continue
				}
				plan, err := bundle.getDeliveryPlan(ctx, q, c, a, managed)
				if err != nil {
					return err
				}
				selected, recorded := agentVersionPreferences(member[a.Key], prev[a.Key], fKey.allowMemberChoice)
				res, _ := plan.resolve(selected, recorded, fallback)
				if res.Source == domain.VersionSourceVersion {
					replacements[a.Key] = res.Candidate.Version
				}
			}
		}
	}
	installedCLIs := bundle.baseInstalledCLIs
	if installedCLIs != nil && len(replacements) > 0 {
		installedCLIs = maps.Clone(installedCLIs)
		for key := range replacements {
			installedCLIs[key] = true
		}
	}
	for _, a := range catalog.agents {
		spec, ok := domain.LookupCLIOverrideSpecByKey(a.Key)
		if !ok || a.Kind != domain.AgentKindBuiltin || result.unavailable[spec.Driver] {
			continue
		}
		if version, installed := replacements[a.Key]; installed {
			if !catalog.allowsOverride(a.Key, version, rt.version) || !domain.CLIOverrideSatisfiesRuntimeConstraint(version, rt.agentConstraint(a)) {
				result.unavailable[spec.Driver] = true
			}
			continue
		}
		chk := bundle.getNoReplaceCheck(ctx, q, c, a, source)
		if chk.err != nil {
			return chk.err
		}
		if chk.unavailable {
			result.unavailable[spec.Driver] = true
		}
		if chk.unverified != nil {
			result.unverified = append(result.unverified, *chk.unverified)
		}
	}
	out := cachedCLIFilterResult{
		installedCLIs: installedCLIs,
		unavailable:   result.unavailable,
		unverified:    result.unverified,
	}
	c.cliFilterCache[fKey] = out
	cfg.InstalledCLIs = out.installedCLIs
	result.apply(cfg)
	return nil
}

func (c *t3PolicyTenantCache) getModelConfig(
	ctx context.Context,
	q *sqlc.Queries,
	inst sqlc.AgentInstance,
	mKey modelConfigKey,
) (cachedModelConfig, error) {
	if cached, ok := c.modelConfigCache[mKey]; ok {
		return cached, nil
	}
	var (
		routes    instanceGatewayRoutes
		providers []adapter.ModelProvider
		protocols []string
		err       error
	)
	switch mKey.source {
	case domain.ModelSourceGateway:
		routes, err = c.instanceGatewayRoutes(ctx, q, inst)
		protocols = routes.availableProtocols()
	case domain.ModelSourceProviders:
		providers, err = c.policyModelProviders(ctx, q, inst, mKey.proxy, false)
		protocols = protocolsFromProviderTypes(TypesOf(providers))
	}
	if err != nil {
		return cachedModelConfig{}, fmt.Errorf("project cached policy routes for %s: %w", inst.ID, err)
	}
	pol := buildInstanceProviderPolicy(c.providerState, c.personal, protocols, mKey.onPool)
	var allowed map[string]bool
	if pol.enforced {
		allowed = pol.neededProtocols
		needed := providerTypesFromProtocols(allowed)
		providers = slices.DeleteFunc(providers, func(p adapter.ModelProvider) bool { return !needed[p.Type] })
	}
	if mKey.source == domain.ModelSourceGateway {
		providers = routes.entriesForProtocols(allowed)
		for i := range providers {
			p := &providers[i]
			p.BaseURL = domain.DefaultModelProxyBaseURL + "/m/" + p.Gateway
			if p.Gateway != adapter.GatewayAnthropic {
				p.BaseURL += "/v1"
			}
			p.APIKey = "og-ph-placeholder"
		}
	}
	out := cachedModelConfig{
		modelProviders:       providers,
		personalLoginDrivers: pol.personalLoginDrivers,
		driverPolicyEnforced: pol.enforced,
		driverPolicies:       pol.driverPolicies,
	}
	c.modelConfigCache[mKey] = out
	return out, nil
}

func (c *t3PolicyTenantCache) evalRouteFilter(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, string, string, error) {
	if !domain.IsEphemeral(inst.DataClass) {
		return false, "", "", nil
	}
	if err := c.ensureGatewayRoutesLoaded(ctx, q); err != nil {
		return false, "", "", fmt.Errorf("project cached policy routes for %s: %w", inst.ID, err)
	}
	lease, ok := c.ephemeralLeaseByInst[inst.ID]
	if !ok || lease.OwnerKind != domain.EphemeralOwnerAgentEval {
		return false, "", "", nil
	}
	trial, ok := c.evalTrialByID[lease.OwnerRefID]
	if !ok {
		return false, "", "", nil
	}
	return true, trial.RouteGroupID, trial.RequestedModel, nil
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
	rv, platforms, rvKey, err := cache.agentRuntimeMetadata(ctx, q, inst)
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	sec := cache.sec
	pool := inst.TargetID.Valid && cache.plat.poolTargetIDs[inst.TargetID.String]
	proxy := domain.RuntimeSupportsProviderHotReload(rv.Features)
	gateway, hot, mcpGateway := proxy, proxy, proxy
	source := domain.InstanceModelSourceFor(sec, s.gatewayEnabled, gateway)

	effPolicyGen := inst.PolicyGeneration
	if lifecycle.LegacyMCPRevocationPending(inst) {
		effPolicyGen = 0
	}
	legacyMCPMode := effPolicyGen == 0
	hasManagedProjection := inst.T3MigrationConfigSeq > 0 && inst.T3MigrationObservedRunOpID != "" && effPolicyGen > 0

	var (
		hasEvalFilter      bool
		evalRouteGroupID   string
		evalRequestedModel string
	)
	if source == domain.ModelSourceGateway {
		hasEvalFilter, evalRouteGroupID, evalRequestedModel, err = cache.evalRouteFilter(ctx, q, inst)
		if err != nil {
			return runtimeagent.Expanded{}, err
		}
	}

	var (
		pkgDeliveryApplied   bool
		allowMemberChoice    bool
		agentVersionsKey     string
		resolvedAgentVersKey string
		rvBlocked            = rv.Status == domain.RuntimeBlocked
		cliSource            = cache.cliSource
		managedCLISource     = cliSource == domain.AgentCLISourceManaged
	)
	if !rvBlocked && cliSource != domain.AgentCLISourceImage {
		if !managedCLISource {
			if s.agentPackages != nil && domain.MemberVersionNotApplied(cliSource, s.agentPackages.objects != nil, rv.Features, s.agentPackages.targetType(ctx, inst)) == "" {
				pkgDeliveryApplied = true
			}
		}
		if managedCLISource || pkgDeliveryApplied {
			allowMemberChoice = cache.tenantPkgPolicy.MemberVersionChoice || domain.IsEphemeral(inst.DataClass)
			if len(inst.AgentVersions) > 0 {
				agentVersionsKey = string(inst.AgentVersions)
			}
			if len(inst.ResolvedAgentVersions) > 0 {
				resolvedAgentVersKey = string(inst.ResolvedAgentVersions)
			}
		}
	}

	cohortEligible := inst.TenantID == cache.tenantID
	if hasManagedProjection {
		trimmedRunOp := strings.TrimSpace(inst.T3MigrationObservedRunOpID)
		if trimmedRunOp == "" || trimmedRunOp != inst.T3MigrationObservedRunOpID || inst.CapabilitySyncRevision < 0 {
			cohortEligible = false
		}
	}

	var cohortKey policyDigestCohortKey
	if cohortEligible {
		hasPkgObjects := s.agentPackages != nil && s.agentPackages.objects != nil
		if cache.cohortResults == nil ||
			cache.cohortGatewayEnabled != s.gatewayEnabled ||
			cache.cohortPackages != s.agentPackages ||
			cache.cohortHasPkgObjects != hasPkgObjects ||
			!bytes.Equal(cache.cohortPolicyJSON, policyJSON) {
			cache.cohortPolicyJSON = bytes.Clone(policyJSON)
			cache.cohortGatewayEnabled = s.gatewayEnabled
			cache.cohortPackages = s.agentPackages
			cache.cohortHasPkgObjects = hasPkgObjects
			cache.cohortResults = map[policyDigestCohortKey]cachedPolicyDigestResult{}
		}
		cohortKey = policyDigestCohortKey{
			projectID:             inst.ProjectID,
			rvKey:                 rvKey,
			onPool:                pool,
			legacyMCPMode:         legacyMCPMode,
			hasManagedProjection:  hasManagedProjection,
			hasEvalFilter:         hasEvalFilter,
			evalRouteGroupID:      evalRouteGroupID,
			evalRequestedModel:    evalRequestedModel,
			mcpOverrideKey:        cache.mcpOverrideKey(inst),
			pkgDeliveryApplied:    pkgDeliveryApplied,
			allowMemberChoice:     allowMemberChoice,
			agentVersions:         agentVersionsKey,
			resolvedAgentVersions: resolvedAgentVersKey,
		}
		if hit, ok := cache.cohortResults[cohortKey]; ok {
			return runtimeagent.Expanded{
				ManagedPolicy:                hit.managedPolicy,
				CanonicalManagedPolicyDigest: hit.digest,
			}, nil
		}
	}

	mCfg, err := cache.getModelConfig(ctx, q, inst, modelConfigKey{
		projectID:          inst.ProjectID,
		source:             source,
		proxy:              proxy,
		onPool:             pool,
		hasEvalFilter:      hasEvalFilter,
		evalRouteGroupID:   evalRouteGroupID,
		evalRequestedModel: evalRequestedModel,
	})
	if err != nil {
		return runtimeagent.Expanded{}, err
	}

	cfg := runtimeagent.ConfigRequest{
		ManagedPolicy:           true,
		TenantT3Policy:          policyJSON,
		ModelGatewayOnly:        source != domain.ModelSourceProviders,
		ModelGatewayUnavailable: source == domain.ModelSourceNone,
		EntryModelEnv:           hot && source != domain.ModelSourceProviders,
		ModelProviders:          mCfg.modelProviders,
		PersonalLoginDrivers:    mCfg.personalLoginDrivers,
		DriverPolicyEnforced:    mCfg.driverPolicyEnforced,
		DriverPolicies:          mCfg.driverPolicies,
	}
	if proxy {
		cfg.ModelBaseURL = domain.DefaultModelProxyBaseURL
	}
	if hasManagedProjection {
		cfg.PolicyGeneration, cfg.ConfigSeq, cfg.RunOpID = effPolicyGen, inst.T3MigrationConfigSeq, inst.T3MigrationObservedRunOpID
	}

	caps := &runtimeagent.Capabilities{Revision: inst.CapabilitySyncRevision, ManagedOnly: sec.CapabilitiesManagedOnly()}
	if err := cache.projectPolicyMCPs(inst, legacyMCPMode, sec.BlocksHighRiskStdioMCP(), mcpGateway, caps); err != nil {
		return runtimeagent.Expanded{}, err
	}

	bundle := cache.getRuntimeBundle(rv, platforms, rvKey)
	if bundle.rtErr != nil {
		return runtimeagent.Expanded{}, bundle.rtErr
	}
	fKey := cliFilterKey{
		rvKey:                 rvKey,
		pkgDeliveryApplied:    pkgDeliveryApplied,
		allowMemberChoice:     allowMemberChoice,
		agentVersions:         agentVersionsKey,
		resolvedAgentVersions: resolvedAgentVersKey,
	}
	if err := cache.filterObservedCLIsCached(ctx, q, bundle, fKey, &cfg); err != nil {
		return runtimeagent.Expanded{}, err
	}
	cfg.Capabilities = caps
	ex, err := runtimeagent.Expand(cfg)
	if err != nil {
		return runtimeagent.Expanded{}, err
	}
	if cohortEligible {
		cache.cohortResults[cohortKey] = cachedPolicyDigestResult{
			managedPolicy: ex.ManagedPolicy,
			digest:        ex.ManagedPolicyDigest(),
		}
	}
	return ex, nil
}
