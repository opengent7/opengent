package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var instanceGatewayProtocols = []string{adapter.GatewayAnthropic, adapter.GatewayResponses, adapter.GatewayChat}

var virtualKeyGatewayProtocols = []string{adapter.GatewayAnthropic, adapter.GatewayResponses, adapter.GatewayChat, domain.GatewayProtocolGemini}

var instanceBuiltinGatewayProtocols = []string{adapter.GatewayAnthropic, adapter.GatewayResponses}

var builtinGatewayAgents = map[string]string{adapter.GatewayAnthropic: "claude-code", adapter.GatewayResponses: "codex"}

const (
	noModelRouteNoRouteGroup       = "no_route_group"
	noModelRouteGatewayUnavailable = "gateway_unavailable"
)

func noModelRouteWarning(agent, protocol, reason string) map[string]any {
	return map[string]any{
		"code": lifecycle.WarningNoModelRoute, "agent": agent, "protocol": protocol, "reason": reason,
		"message": lifecycle.NoModelRouteMessage,
	}
}

func (r instanceGatewayRoutes) missingBuiltinWarnings(source domain.InstanceModelSource) []map[string]any {
	targets := make([]driverWarnTarget, 0, len(instanceBuiltinGatewayProtocols))
	for _, p := range instanceBuiltinGatewayProtocols {
		targets = append(targets, driverWarnTarget{agentKey: builtinGatewayAgents[p], protocol: p})
	}
	return r.missingDriverWarnings(source, targets)
}

func (r instanceGatewayRoutes) missingDriverWarnings(source domain.InstanceModelSource, targets []driverWarnTarget) []map[string]any {
	reason := noModelRouteNoRouteGroup
	if source != domain.ModelSourceGateway {
		reason = noModelRouteGatewayUnavailable
	}
	var out []map[string]any
	for _, t := range targets {
		if t.protocol == "" {
			continue
		}
		if len(r.Models[t.protocol]) == 0 {
			out = append(out, noModelRouteWarning(t.agentKey, t.protocol, reason))
		}
	}
	return out
}

const EnvModelGateway = "T3CODE_OPENGENT_MODEL_GATEWAY"

const EnvModelGatewayPending = "pending"

type instanceGatewayRoutes struct {
	Models           map[string][]adapter.Model
	RouteGroupIDs    []string
	RouteGroupBySlug map[string]string
}

func (r instanceGatewayRoutes) entries() []adapter.ModelProvider {
	return r.entriesForProtocols(nil)
}

func (r instanceGatewayRoutes) managedTypes() []string {
	var out []string
	for _, e := range r.entries() {
		if !slices.Contains(out, e.Type) {
			out = append(out, e.Type)
		}
	}
	return out
}

func (r instanceGatewayRoutes) entriesForProtocols(allowed map[string]bool) []adapter.ModelProvider {
	var out []adapter.ModelProvider
	for _, proto := range instanceGatewayProtocols {
		if allowed != nil && !allowed[proto] {
			continue
		}
		if models := r.Models[proto]; len(models) > 0 {
			out = append(out, adapter.ModelProvider{Gateway: proto, Type: adapter.GatewayType(proto), Models: models})
		}
	}
	return out
}

func (r instanceGatewayRoutes) availableProtocols() []string {
	out := make([]string, 0, len(instanceGatewayProtocols))
	for _, proto := range instanceGatewayProtocols {
		if len(r.Models[proto]) > 0 {
			out = append(out, proto)
		}
	}
	return out
}

func (r instanceGatewayRoutes) applyEnvForProtocols(env map[string]string, allowed map[string]bool) {
	if len(r.entriesForProtocols(allowed)) > 0 {
		env[EnvModelGateway] = "1"
		return
	}
	env[EnvModelGateway] = EnvModelGatewayPending
}

type parsedProjectRouteGroup struct {
	row     sqlc.ListInstanceModelRoutesRow
	members []domain.RouteMember
}

func parseProjectRouteGroups(groups []sqlc.ListInstanceModelRoutesRow, projectID string) ([]parsedProjectRouteGroup, []string, error) {
	var allowed []parsedProjectRouteGroup
	var providerIDs []string
	seenProviders := map[string]struct{}{}
	for _, g := range groups {
		if !domain.ProjectAllowed(g.AllowedProjectIds, projectID) {
			continue
		}
		var members []domain.RouteMember
		if err := json.Unmarshal(g.MembersSnapshot, &members); err != nil {
			return nil, nil, fmt.Errorf("decode members of route group %s: %w", g.RouteGroupID, err)
		}
		for _, m := range members {
			if _, seen := seenProviders[m.ProviderID]; !seen {
				seenProviders[m.ProviderID] = struct{}{}
				providerIDs = append(providerIDs, m.ProviderID)
			}
		}
		allowed = append(allowed, parsedProjectRouteGroup{row: g, members: members})
	}
	return allowed, providerIDs, nil
}

func assembleProjectGatewayRoutes(
	allowed []parsedProjectRouteGroup,
	projectID string,
	protocols []string,
	providers []sqlc.ListModelRouteProvidersRow,
	entries []sqlc.ListModelRouteCatalogEntriesRow,
	accounts []sqlc.ListModelRouteAccountsRow,
	tenantDef domain.ModelGatewayDefaultModels,
	projDef domain.ModelGatewayDefaultModels,
) instanceGatewayRoutes {
	out := instanceGatewayRoutes{Models: map[string][]adapter.Model{}, RouteGroupBySlug: map[string]string{}}
	if len(allowed) == 0 {
		return out
	}
	catalog := newCatalogIndex(entries)
	withAccount := map[string]bool{}
	for _, a := range accounts {
		withAccount[a.ProviderID] = true
	}
	providerByID := map[string]sqlc.ListModelRouteProvidersRow{}
	for _, p := range providers {
		if p.Status == domain.GatewayStatusActive && domain.ProjectAllowed(p.AllowedProjectIds, projectID) &&
			(p.ProviderKind == domain.GatewayKindExternal || withAccount[p.ID]) {
			providerByID[p.ID] = p
		}
	}
	for _, g := range allowed {
		served := false
		for _, proto := range protocols {
			client := wire.Protocol(proto)
			if !slices.ContainsFunc(g.members, func(m domain.RouteMember) bool {
				p, ok := providerByID[m.ProviderID]
				if !ok {
					return false
				}
				if _, hasURL := gatewayProtocolURL(p, m.Protocol); !hasURL {
					return false
				}
				up := wire.Protocol(m.Protocol)
				_, servedByCatalog := catalog.serves(m)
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
		reorderModelsByDefaults(out.Models, tenantDef, projDef)
	}
	return out
}

func (s *ModelProviderService) instanceGatewayModelsPooled(
	ctx context.Context,
	pool *pgxpool.Pool,
	inst sqlc.AgentInstance,
	opts lifecycle.ConfigOptions,
	out *runtimeagent.ModelsRequest,
) (bool, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer conn.Release()

	pgxConn := conn.Conn()
	committed := false
	defer func() {
		if !committed {
			cleanupPooledTxConn(ctx, pgxConn)
		}
	}()

	canUseGateway := s.gatewayEnabled && opts.Substitute && opts.ModelGateway
	hasProject := inst.ProjectID != ""
	isEphemeral := domain.IsEphemeral(inst.DataClass)
	rtID := effectiveInstanceRuntimeVersionID(inst)
	wantRT := rtID != ""
	wantNode := inst.NodeID.Valid
	wantTarget := !wantNode && inst.TargetID.Valid

	s1 := &pgx.Batch{}
	s1.Queue("begin isolation level repeatable read")
	s1.Queue(instanceAccessSetScopeSQL, inst.TenantID, "", "")
	s1CapQ := sqlc.New(&serviceBatchCaptureDBTX{batch: s1})
	_, _ = s1CapQ.GetTenantSecurityPolicy(ctx, inst.TenantID)
	if !canUseGateway {
		s1.Queue("commit")
	} else {
		_, _ = s1CapQ.ListInstanceModelRoutes(ctx, inst.TenantID)
		_, _ = s1CapQ.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		_, _ = s1CapQ.ListTenantProviders(ctx, inst.TenantID)
		_, _ = s1CapQ.ListAgentDefinitions(ctx)
		_, _ = s1CapQ.ListTenantAgents(ctx, inst.TenantID)
		_, _ = s1CapQ.GetPlatformProviderPolicy(ctx)
		if hasProject {
			_, _ = s1CapQ.GetProjectModelGatewayDefaults(ctx, sqlc.GetProjectModelGatewayDefaultsParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		}
		if isEphemeral {
			_, _ = s1CapQ.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		}
		if wantRT {
			_, _ = s1CapQ.GetRuntimeVersionByID(ctx, rtID)
		}
		if wantNode {
			_, _ = s1CapQ.GetNodeArchAndCluster(ctx, sqlc.GetNodeArchAndClusterParams{TenantID: inst.TenantID, ID: inst.NodeID.String})
		} else if wantTarget {
			_, _ = s1CapQ.GetTargetType(ctx, sqlc.GetTargetTypeParams{TenantID: inst.TenantID, ID: inst.TargetID.String})
			_, _ = s1CapQ.ListTargetNodesArchAndCluster(ctx, sqlc.ListTargetNodesArchAndClusterParams{TenantID: inst.TenantID, TargetID: inst.TargetID.String})
		}
		_, _ = s1CapQ.GetAgentPackageSettings(ctx)
		_, _ = s1CapQ.GetTenantAgentPackagePolicy(ctx, inst.TenantID)
		_, _ = s1CapQ.ListRuntimeCLIOverrides(ctx)
		_, _ = s1CapQ.ListAllAgentVersions(ctx)
	}

	s1BR := pgxConn.SendBatch(ctx, s1)
	if _, err := s1BR.Exec(); err != nil {
		_ = s1BR.Close()
		return false, fmt.Errorf("begin tx: %w", err)
	}
	if _, err := s1BR.Exec(); err != nil {
		_ = s1BR.Close()
		return false, fmt.Errorf("set scope: %w", err)
	}
	s1RepQ := sqlc.New(&serviceBatchReplayDBTX{br: s1BR})
	rawPolicy, err := s1RepQ.GetTenantSecurityPolicy(ctx, inst.TenantID)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	policy, err := domain.ParseSecurityPolicy(rawPolicy)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	if !canUseGateway {
		tag, commitErr := s1BR.Exec()
		closeErr := s1BR.Close()
		if commitErr != nil {
			return false, fmt.Errorf("commit tx: %w", commitErr)
		}
		if tag.String() == "ROLLBACK" {
			return false, fmt.Errorf("commit tx: %w", pgx.ErrTxCommitRollback)
		}
		if tag.String() != "COMMIT" {
			return false, fmt.Errorf("commit tx: unexpected command tag %q", tag.String())
		}
		if closeErr != nil {
			return false, closeErr
		}
		committed = true
		return false, nil
	}
	if domain.InstanceModelSourceFor(policy, s.gatewayEnabled, opts.Substitute && opts.ModelGateway) != domain.ModelSourceGateway {
		_ = s1BR.Close()
		return false, nil
	}

	routeGroups, err := s1RepQ.ListInstanceModelRoutes(ctx, inst.TenantID)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	onPool, err := s1RepQ.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	tpRows, err := s1RepQ.ListTenantProviders(ctx, inst.TenantID)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	agentDefs, err := s1RepQ.ListAgentDefinitions(ctx)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	taRows, err := s1RepQ.ListTenantAgents(ctx, inst.TenantID)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	rawPlatProviderPolicy, err := s1RepQ.GetPlatformProviderPolicy(ctx)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	var projDef domain.ModelGatewayDefaultModels
	if hasProject {
		rawProj, perr := s1RepQ.GetProjectModelGatewayDefaults(ctx, sqlc.GetProjectModelGatewayDefaultsParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if perr != nil && !errors.Is(perr, pgx.ErrNoRows) {
			_ = s1BR.Close()
			return false, perr
		}
		if perr == nil {
			if parsed, derr := domain.ParseModelGatewayDefaultModels(rawProj); derr == nil {
				projDef = parsed
			}
		}
	}
	var (
		hasEvalLease bool
		evalTrialID  string
	)
	if isEphemeral {
		lease, lerr := s1RepQ.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
			_ = s1BR.Close()
			return false, lerr
		}
		if lerr == nil && lease.OwnerKind == domain.EphemeralOwnerAgentEval {
			hasEvalLease = true
			evalTrialID = lease.OwnerRefID
		}
	}
	var (
		rv      sqlc.RuntimeVersion
		rtFound bool
	)
	if wantRT {
		rv, err = s1RepQ.GetRuntimeVersionByID(ctx, rtID)
		if err != nil && (!errors.Is(err, pgx.ErrNoRows) || inst.TenantID == "") {
			_ = s1BR.Close()
			return false, err
		}
		rtFound = err == nil && rv.ID != ""
	}
	var platforms []string
	switch {
	case wantNode:
		node, nerr := s1RepQ.GetNodeArchAndCluster(ctx, sqlc.GetNodeArchAndClusterParams{TenantID: inst.TenantID, ID: inst.NodeID.String})
		if nerr != nil && !errors.Is(nerr, pgx.ErrNoRows) {
			_ = s1BR.Close()
			return false, nerr
		}
		if nerr == nil {
			platforms = packagePlatformsForArches(lifecycle.CandidateArches(node.Arch, node.Cluster))
		}
	case wantTarget:
		targetType, terr := s1RepQ.GetTargetType(ctx, sqlc.GetTargetTypeParams{TenantID: inst.TenantID, ID: inst.TargetID.String})
		if terr != nil && !errors.Is(terr, pgx.ErrNoRows) {
			_ = s1BR.Close()
			return false, terr
		}
		targetNodes, tnerr := s1RepQ.ListTargetNodesArchAndCluster(ctx, sqlc.ListTargetNodesArchAndClusterParams{TenantID: inst.TenantID, TargetID: inst.TargetID.String})
		if tnerr != nil {
			_ = s1BR.Close()
			return false, tnerr
		}
		if terr == nil {
			if targetType == "sandbox" {
				platforms = packagePlatformsForArches([]string{domain.SandboxImageArch})
			} else {
				var arches []string
				allPlatforms := false
				for _, node := range targetNodes {
					candidates := lifecycle.CandidateArches(node.Arch, node.Cluster)
					if len(candidates) == 0 {
						allPlatforms = true
						break
					}
					for _, arch := range candidates {
						if !slices.Contains(arches, arch) {
							arches = append(arches, arch)
						}
					}
				}
				if allPlatforms || len(arches) == 0 {
					platforms = agentartifact.Platforms
				} else {
					platforms = packagePlatformsForArches(arches)
				}
			}
		}
	default:
		platforms = agentartifact.Platforms
	}

	rawPkgSettings, err := s1RepQ.GetAgentPackageSettings(ctx)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	rawTenantPkgPol, err := s1RepQ.GetTenantAgentPackagePolicy(ctx, inst.TenantID)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	cliOverrides, err := s1RepQ.ListRuntimeCLIOverrides(ctx)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	agentVersions, err := s1RepQ.ListAllAgentVersions(ctx)
	if err != nil {
		_ = s1BR.Close()
		return false, err
	}
	if err := s1BR.Close(); err != nil {
		return false, err
	}

	allowedGroups, providerIDs, err := parseProjectRouteGroups(routeGroups, inst.ProjectID)
	if err != nil {
		return false, err
	}

	var (
		routeProviders []sqlc.ListModelRouteProvidersRow
		routeEntries   []sqlc.ListModelRouteCatalogEntriesRow
		routeAccounts  []sqlc.ListModelRouteAccountsRow
		evalTrial      sqlc.EvalTrial
		hasEvalTrial   bool
	)
	if len(providerIDs) > 0 || hasEvalLease {
		s2 := &pgx.Batch{}
		s2CapQ := sqlc.New(&serviceBatchCaptureDBTX{batch: s2})
		if len(providerIDs) > 0 {
			_, _ = s2CapQ.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: inst.TenantID, ProviderIds: providerIDs})
			_, _ = s2CapQ.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: inst.TenantID, ProviderIds: providerIDs})
			_, _ = s2CapQ.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: inst.TenantID, ProviderIds: providerIDs})
		}
		if hasEvalLease {
			_, _ = s2CapQ.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: inst.TenantID, ID: evalTrialID})
		}
		s2BR := pgxConn.SendBatch(ctx, s2)
		s2RepQ := sqlc.New(&serviceBatchReplayDBTX{br: s2BR})
		if len(providerIDs) > 0 {
			if routeProviders, err = s2RepQ.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: inst.TenantID, ProviderIds: providerIDs}); err != nil {
				_ = s2BR.Close()
				return false, err
			}
			if routeEntries, err = s2RepQ.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: inst.TenantID, ProviderIds: providerIDs}); err != nil {
				_ = s2BR.Close()
				return false, err
			}
			if routeAccounts, err = s2RepQ.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: inst.TenantID, ProviderIds: providerIDs}); err != nil {
				_ = s2BR.Close()
				return false, err
			}
		}
		if hasEvalLease {
			evalTrial, err = s2RepQ.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: inst.TenantID, ID: evalTrialID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				_ = s2BR.Close()
				return false, err
			}
			hasEvalTrial = err == nil
		}
		if err := s2BR.Close(); err != nil {
			return false, err
		}
	}

	routes := assembleProjectGatewayRoutes(
		allowedGroups, inst.ProjectID, instanceGatewayProtocols,
		routeProviders, routeEntries, routeAccounts,
		policy.ModelGatewayDefaultModels, projDef,
	)
	if hasEvalTrial {
		routes = filterInstanceGatewayRoutesForEvalArm(routes, evalTrial.RouteGroupID, evalTrial.RequestedModel)
	}

	platProviderPolicy, err := domain.ParsePlatformProviderPolicy(rawPlatProviderPolicy)
	if err != nil {
		return false, err
	}
	providerState, preloadedAgents, err := buildTenantProviderStateFromRows(tpRows, agentDefs, taRows)
	if err != nil {
		return false, err
	}
	effPersonal := domain.EffectivePersonalLoginDrivers(platProviderPolicy, policy.ProviderPolicySwitches)
	providerPol := buildInstanceProviderPolicy(providerState, effPersonal, routes.availableProtocols(), onPool)

	out.PersonalLoginPolicySet = true
	out.PersonalLoginDrivers = providerPol.personalLoginDrivers
	var allowed map[string]bool
	if providerPol.enforced {
		allowed = providerPol.neededProtocols
		out.DriverPolicyEnforced = true
		out.DriverPolicies = providerPol.driverPolicies
	}
	cfg := runtimeagent.ConfigRequest{
		DriverPolicies: out.DriverPolicies, DriverPolicyEnforced: out.DriverPolicyEnforced,
		PersonalLoginDrivers: out.PersonalLoginDrivers,
	}

	q := sqlc.New(pgxConn)
	var rt agentDeliveryRuntime
	if inst.TenantID != "" && rtFound {
		image := inst.Image
		retained := inst.SandboxImage.Valid && inst.SandboxImage.String != "" &&
			(inst.SandboxImage.String != inst.Image || rv.ID != inst.RuntimeVersionID)
		if retained {
			image, platforms, err = retainedSandboxBase(ctx, q, inst, rv, platforms)
		} else if inst.CustomImageID.Valid || inst.CustomImageBuildID.Valid {
			image, platforms, err = agentCustomImageBase(ctx, q, inst, platforms, rv)
		}
		if err != nil {
			return false, err
		}
		if len(platforms) == 0 || image != rv.ImageRef || domain.ValidateImageRef(image) != nil {
			rv.InstalledClis, rv.InstalledClisKnown = nil, false
			if retained || image != "" || inst.TargetID.Valid || inst.NodeID.Valid || inst.CustomImageID.Valid || inst.CustomImageBuildID.Valid {
				rv.Features = nil
				if len(platforms) > 0 && domain.ValidateImageRef(image) == nil {
					variants, verr := q.ListRuntimeVersionVariants(ctx, rv.ID)
					if verr != nil {
						return false, verr
					}
					if variant, ok := matchingAgentVariant(variants, image, platforms); ok {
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
			rv = blocked
			platforms = nil
		}
		rt, err = deliveryRuntimeFromMetadata(rv, platforms)
		if err != nil {
			return false, err
		}
	} else {
		rt, err = deliveryRuntimeFromMetadata(rv, nil)
		if err != nil {
			return false, err
		}
	}

	pkgSettings, err := domain.ParseAgentPackageSettings(rawPkgSettings)
	if err != nil {
		return false, err
	}
	tenantPkgPol, err := domain.ParseTenantAgentPackagePolicy(rawTenantPkgPol)
	if err != nil {
		return false, err
	}
	if err := filterObservedCLIsPreloadedInMemory(ctx, q, inst, rt, &cfg, opts.ModelSyncStatus, pkgSettings, tenantPkgPol, cliOverrides, preloadedAgents, agentVersions); err != nil {
		return false, err
	}

	out.DriverPolicies, out.DriverPolicyEnforced = cfg.DriverPolicies, cfg.DriverPolicyEnforced
	out.PersonalLoginDrivers = cfg.PersonalLoginDrivers
	out.ModelProviders = append(out.ModelProviders, routes.entriesForProtocols(allowed)...)
	out.ApplyRemovals = policy.ApplyModelRemovals()
	allowUnrouted := !policy.AllModelEnvManaged()
	out.AllowUnroutedMemberModelEnv = &allowUnrouted
	out.ManagedModelTypesSet = true
	if policy.AllModelEnvManaged() {
		out.ManagedModelTypes = slices.Clone(domain.ModelProviderTypes)
	} else {
		out.ManagedModelTypes = routes.managedTypes()
	}

	s3 := &pgx.Batch{}
	capExec := &serviceBatchExecCaptureDBTX{batch: s3}
	if len(providerPol.poolDisabledDrivers) > 0 {
		if err := lifecycle.EmitInstanceWarning(ctx, sqlc.New(capExec), inst, poolGVisorIncompatibleWarning(providerPol.poolDisabledDrivers)); err != nil {
			return false, err
		}
	}
	s3.Queue("commit")
	s3BR := pgxConn.SendBatch(ctx, s3)
	for range capExec.count {
		if _, err := s3BR.Exec(); err != nil {
			_ = s3BR.Close()
			return false, err
		}
	}
	tag, commitErr := s3BR.Exec()
	closeErr := s3BR.Close()
	if commitErr != nil {
		return false, fmt.Errorf("commit tx: %w", commitErr)
	}
	if tag.String() == "ROLLBACK" {
		return false, fmt.Errorf("commit tx: %w", pgx.ErrTxCommitRollback)
	}
	if tag.String() != "COMMIT" {
		return false, fmt.Errorf("commit tx: unexpected command tag %q", tag.String())
	}
	if closeErr != nil {
		return false, closeErr
	}
	committed = true
	return true, nil
}

func filterObservedCLIsPreloadedInMemory(
	ctx context.Context,
	q *sqlc.Queries,
	inst sqlc.AgentInstance,
	rt agentDeliveryRuntime,
	cfg *runtimeagent.ConfigRequest,
	status *runtimeagent.StatusResponse,
	settings domain.AgentPackageSettings,
	tenant domain.TenantAgentPackagePolicy,
	rows []sqlc.RuntimeCliOverride,
	preloaded preloadedAgentCatalogRows,
	versions []sqlc.AgentVersion,
) error {
	source := domain.EffectiveAgentCLISource(settings, tenant)
	agents := slices.Clone(preloaded.agents)
	catalog := agentDeliveryCatalog{
		overrideBlocks:  applyOverrideBlocks(agents, versions, rows),
		agents:          agents,
		versions:        versions,
		versionsByAgent: groupVersionsByAgent(versions),
		byAgent:         make(map[string]sqlc.TenantAgent, len(preloaded.tenantAgents)),
	}
	for _, row := range preloaded.tenantAgents {
		catalog.byAgent[row.AgentID] = row
	}
	result := cliDeliveryResult{unavailable: map[string]bool{}}
	if status != nil {
		rt.observeImage(status.Manifest.ImageCLIInventory())
	}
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
	if status == nil {
		if err := projectPlannedCLIs(ctx, q, inst, rt, catalog, settings, tenant, nil, replacements); err != nil {
			return err
		}
		if cfg.InstalledCLIs != nil {
			for key := range replacements {
				cfg.InstalledCLIs[key] = true
			}
		}
	} else {
		var err error
		replacements, err = result.observedVersions(status, source, replacements, blockedOverrideBuilds(rows), catalog, rt)
		if err != nil {
			return err
		}
	}
	if err := result.checkCLIInventory(catalog, rt, source, replacements); err != nil {
		return err
	}
	result.apply(cfg)
	return nil
}

func (s *ModelProviderService) InstanceGatewayModels(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (runtimeagent.ModelsRequest, bool, error) {
	scope := store.Scope{TenantID: inst.TenantID, RepeatableRead: true}
	pool := storePool(s.store)
	for attempt := 0; ; attempt++ {
		out := runtimeagent.ModelsRequest{ModelProviders: []adapter.ModelProvider{}}
		ok := false
		var err error
		if pool != nil {
			ok, err = s.instanceGatewayModelsPooled(ctx, pool, inst, opts, &out)
		} else {
			err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
				rawPolicy, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
				if err != nil {
					return err
				}
				policy, err := domain.ParseSecurityPolicy(rawPolicy)
				if err != nil {
					return err
				}
				if domain.InstanceModelSourceFor(policy, s.gatewayEnabled, opts.Substitute && opts.ModelGateway) != domain.ModelSourceGateway {
					return nil
				}
				routes, err := listInstanceGatewayRoutesWithPolicy(ctx, q, inst, &policy)
				if err != nil {
					return err
				}
				onPool, err := q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
				if err != nil {
					return err
				}
				providerPol, preloadedAgents, err := resolveInstanceProviderPolicyWithPolicy(ctx, q, inst.TenantID, policy, routes.availableProtocols(), onPool)
				if err != nil {
					return err
				}
				if len(providerPol.poolDisabledDrivers) > 0 {
					if err := lifecycle.EmitInstanceWarning(ctx, q, inst, poolGVisorIncompatibleWarning(providerPol.poolDisabledDrivers)); err != nil {
						return err
					}
				}
				out.PersonalLoginPolicySet = true
				out.PersonalLoginDrivers = providerPol.personalLoginDrivers
				var allowed map[string]bool
				if providerPol.enforced {
					allowed = providerPol.neededProtocols
					out.DriverPolicyEnforced = true
					out.DriverPolicies = providerPol.driverPolicies
				}
				cfg := runtimeagent.ConfigRequest{
					DriverPolicies: out.DriverPolicies, DriverPolicyEnforced: out.DriverPolicyEnforced,
					PersonalLoginDrivers: out.PersonalLoginDrivers,
				}
				rt, err := loadAgentDeliveryRuntime(ctx, q, inst, agentRuntimeRunning)
				if err != nil {
					return err
				}
				if err := filterObservedCLIsWithPreloaded(ctx, q, inst, rt, &cfg, opts.ModelSyncStatus, nil, &preloadedAgents); err != nil {
					return err
				}
				out.DriverPolicies, out.DriverPolicyEnforced = cfg.DriverPolicies, cfg.DriverPolicyEnforced
				out.PersonalLoginDrivers = cfg.PersonalLoginDrivers
				out.ModelProviders = append(out.ModelProviders, routes.entriesForProtocols(allowed)...)
				out.ApplyRemovals = policy.ApplyModelRemovals()
				allowUnrouted := !policy.AllModelEnvManaged()
				out.AllowUnroutedMemberModelEnv = &allowUnrouted
				out.ManagedModelTypesSet = true
				if policy.AllModelEnvManaged() {
					out.ManagedModelTypes = slices.Clone(domain.ModelProviderTypes)
				} else {
					out.ManagedModelTypes = routes.managedTypes()
				}
				ok = true
				return nil
			})
		}
		if err == nil {
			return out, ok, nil
		}
		var pgErr *pgconn.PgError
		if attempt >= 2 || ctx.Err() != nil || !errors.As(err, &pgErr) || (pgErr.Code != "40001" && pgErr.Code != "40P01") {
			return out, false, fmt.Errorf("instance gateway models of %s: %w", inst.ID, err)
		}
	}
}

func listInstanceGatewayRoutes(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (instanceGatewayRoutes, error) {
	return listInstanceGatewayRoutesWithPolicy(ctx, q, inst, nil)
}

func listInstanceGatewayRoutesWithPolicy(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, preloadedPolicy *domain.SecurityPolicy) (instanceGatewayRoutes, error) {
	routes, err := listProjectGatewayRoutesForProtocolsWithPolicy(ctx, q, inst.TenantID, inst.ProjectID, instanceGatewayProtocols, preloadedPolicy)
	if err != nil || !domain.IsEphemeral(inst.DataClass) {
		return routes, err
	}
	lease, err := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{
		TenantID: inst.TenantID, InstanceID: inst.ID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return routes, nil
		}
		return routes, err
	}
	if lease.OwnerKind != domain.EphemeralOwnerAgentEval {
		return routes, nil
	}
	trial, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: inst.TenantID, ID: lease.OwnerRefID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return routes, nil
		}
		return routes, err
	}
	return filterInstanceGatewayRoutesForEvalArm(routes, trial.RouteGroupID, trial.RequestedModel), nil
}

func filterInstanceGatewayRoutesForEvalArm(routes instanceGatewayRoutes, routeGroupID, requestedModel string) instanceGatewayRoutes {
	if routeGroupID == "" && requestedModel == "" {
		return routes
	}
	out := instanceGatewayRoutes{
		Models:           map[string][]adapter.Model{},
		RouteGroupBySlug: map[string]string{},
	}
	for proto, models := range routes.Models {
		for _, m := range models {
			rg := routes.RouteGroupBySlug[m.Slug]
			if routeGroupID != "" && rg != routeGroupID {
				continue
			}
			if requestedModel != "" && m.Slug != requestedModel {
				continue
			}
			out.Models[proto] = append(out.Models[proto], m)
			if rg != "" {
				out.RouteGroupBySlug[m.Slug] = rg
				if !slices.Contains(out.RouteGroupIDs, rg) {
					out.RouteGroupIDs = append(out.RouteGroupIDs, rg)
				}
			}
		}
	}
	return out
}

func listProjectGatewayRoutes(ctx context.Context, q *sqlc.Queries, tenantID, projectID string) (instanceGatewayRoutes, error) {
	return listProjectGatewayRoutesForProtocols(ctx, q, tenantID, projectID, instanceGatewayProtocols)
}

func listProjectGatewayRoutesForProtocols(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, protocols []string) (instanceGatewayRoutes, error) {
	return listProjectGatewayRoutesForProtocolsWithPolicy(ctx, q, tenantID, projectID, protocols, nil)
}

func listProjectGatewayRoutesForProtocolsWithPolicy(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, protocols []string, preloadedPolicy *domain.SecurityPolicy) (instanceGatewayRoutes, error) {
	out := instanceGatewayRoutes{Models: map[string][]adapter.Model{}, RouteGroupBySlug: map[string]string{}}
	groups, err := q.ListInstanceModelRoutes(ctx, tenantID)
	if err != nil {
		return out, err
	}
	type group struct {
		row     sqlc.ListInstanceModelRoutesRow
		members []domain.RouteMember
	}
	var allowed []group
	var providerIDs []string
	seenProviders := map[string]struct{}{}
	for _, g := range groups {
		if !domain.ProjectAllowed(g.AllowedProjectIds, projectID) {
			continue
		}
		var members []domain.RouteMember
		if err := json.Unmarshal(g.MembersSnapshot, &members); err != nil {
			return out, fmt.Errorf("decode members of route group %s: %w", g.RouteGroupID, err)
		}
		for _, m := range members {
			if _, seen := seenProviders[m.ProviderID]; !seen {
				seenProviders[m.ProviderID] = struct{}{}
				providerIDs = append(providerIDs, m.ProviderID)
			}
		}
		allowed = append(allowed, group{row: g, members: members})
	}
	if len(providerIDs) == 0 {
		return out, nil
	}
	providers, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: tenantID, ProviderIds: providerIDs})
	if err != nil {
		return out, err
	}
	entries, err := q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: tenantID, ProviderIds: providerIDs})
	if err != nil {
		return out, err
	}
	catalog := newCatalogIndex(entries)
	accounts, err := q.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: tenantID, ProviderIds: providerIDs})
	if err != nil {
		return out, err
	}
	withAccount := map[string]bool{}
	for _, a := range accounts {
		withAccount[a.ProviderID] = true
	}
	providerByID := map[string]sqlc.ListModelRouteProvidersRow{}
	for _, p := range providers {
		if p.Status == domain.GatewayStatusActive && domain.ProjectAllowed(p.AllowedProjectIds, projectID) &&
			(p.ProviderKind == domain.GatewayKindExternal || withAccount[p.ID]) {
			providerByID[p.ID] = p
		}
	}
	for _, g := range allowed {
		served := false
		for _, proto := range protocols {
			client := wire.Protocol(proto)
			if !slices.ContainsFunc(g.members, func(m domain.RouteMember) bool {
				p, ok := providerByID[m.ProviderID]
				if !ok {
					return false
				}
				if _, hasURL := gatewayProtocolURL(p, m.Protocol); !hasURL {
					return false
				}
				up := wire.Protocol(m.Protocol)
				_, servedByCatalog := catalog.serves(m)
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
	if err := applyDefaultModelOrdering(ctx, q, tenantID, projectID, out.Models, preloadedPolicy); err != nil {
		return out, err
	}
	return out, nil
}

func applyDefaultModelOrdering(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, modelsByProto map[string][]adapter.Model, preloadedPolicy *domain.SecurityPolicy) error {
	if len(modelsByProto) == 0 {
		return nil
	}
	var tenantDef, projDef domain.ModelGatewayDefaultModels
	if preloadedPolicy != nil {
		tenantDef = preloadedPolicy.ModelGatewayDefaultModels
	} else {
		rawPolicy, err := q.GetTenantSecurityPolicy(ctx, tenantID)
		if err != nil {
			return err
		}
		if pol, perr := domain.ParseSecurityPolicy(rawPolicy); perr == nil {
			tenantDef = pol.ModelGatewayDefaultModels
		}
	}
	if projectID != "" {
		rawProj, perr := q.GetProjectModelGatewayDefaults(ctx, sqlc.GetProjectModelGatewayDefaultsParams{
			TenantID: tenantID, ID: projectID,
		})
		if perr != nil && !errors.Is(perr, pgx.ErrNoRows) {
			return perr
		}
		if perr == nil {
			if parsed, derr := domain.ParseModelGatewayDefaultModels(rawProj); derr == nil {
				projDef = parsed
			}
		}
	}
	reorderModelsByDefaults(modelsByProto, tenantDef, projDef)
	return nil
}

func reorderModelsByDefaults(modelsByProto map[string][]adapter.Model, tenantDef, projectDef domain.ModelGatewayDefaultModels) {
	eff := tenantDef.Overlay(projectDef)
	for _, proto := range instanceGatewayProtocols {
		list := modelsByProto[proto]
		if len(list) <= 1 {
			continue
		}
		preferred := eff.ForProtocol(proto)
		if preferred == "" {
			continue
		}
		idx := slices.IndexFunc(list, func(m adapter.Model) bool { return m.Slug == preferred })
		if idx <= 0 {
			continue
		}
		picked := list[idx]
		reordered := make([]adapter.Model, 0, len(list))
		reordered = append(reordered, picked)
		reordered = append(reordered, list[:idx]...)
		reordered = append(reordered, list[idx+1:]...)
		modelsByProto[proto] = reordered
	}
}

func projectScopesOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(a) == 1 {
		return slices.Contains(b, a[0])
	}
	if len(a) <= 64/len(b) {
		for _, id := range a {
			if slices.Contains(b, id) {
				return true
			}
		}
		return false
	}
	if slices.IsSorted(a) && slices.IsSorted(b) {
		for i, j := 0, 0; i < len(a) && j < len(b); {
			switch {
			case a[i] < b[j]:
				i++
			case a[i] > b[j]:
				j++
			default:
				return true
			}
		}
		return false
	}
	set := make(map[string]struct{}, len(a))
	for _, id := range a {
		set[id] = struct{}{}
	}
	for _, id := range b {
		if _, ok := set[id]; ok {
			return true
		}
	}
	return false
}

func tenantAvailableModelProviderTypes(ctx context.Context, q *sqlc.Queries, tenantID string) ([]string, error) {
	rawPolicy, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	policy, err := domain.ParseSecurityPolicy(rawPolicy)
	if err != nil {
		return nil, err
	}
	if !policy.InstanceModelGateway {
		return q.ListTenantModelProviderTypes(ctx, tenantID)
	}
	return tenantGatewayProviderTypes(ctx, q, tenantID)
}

func protocolsFromProviderTypes(types []string) []string {
	var out []string
	add := func(p string) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, t := range types {
		switch t {
		case "anthropic":
			add(adapter.GatewayAnthropic)
		case "openai":
			add(adapter.GatewayResponses)
			add(adapter.GatewayChat)
		}
	}
	return out
}

func providerTypesFromProtocols(protocols map[string]bool) map[string]bool {
	out := map[string]bool{}
	for proto, ok := range protocols {
		if !ok {
			continue
		}
		if t := adapter.GatewayType(proto); t != "" {
			out[t] = true
		}
	}
	return out
}

func tenantAvailableGatewayProtocols(ctx context.Context, q *sqlc.Queries, tenantID string) ([]string, error) {
	rawPolicy, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	policy, err := domain.ParseSecurityPolicy(rawPolicy)
	if err != nil {
		return nil, err
	}
	if !policy.InstanceModelGateway {
		types, err := q.ListTenantModelProviderTypes(ctx, tenantID)
		if err != nil {
			return nil, err
		}
		return protocolsFromProviderTypes(types), nil
	}
	return tenantGatewayProtocols(ctx, q, tenantID)
}

type tenantGatewayRouteIndex struct {
	parsed       []parsedInstanceRouteGroup
	providerByID map[string]sqlc.ListModelRouteProvidersRow
	catalog      catalogIndex
}

type parsedInstanceRouteGroup struct {
	row     sqlc.ListInstanceModelRoutesRow
	members []domain.RouteMember
}

func loadTenantGatewayRouteIndex(ctx context.Context, q *sqlc.Queries, tenantID string) (tenantGatewayRouteIndex, error) {
	return loadTenantGatewayRouteIndexTx(ctx, nil, q, tenantID)
}

func loadTenantGatewayRouteIndexTx(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID string) (tenantGatewayRouteIndex, error) {
	groups, err := q.ListInstanceModelRoutes(ctx, tenantID)
	if err != nil {
		return tenantGatewayRouteIndex{}, err
	}
	var parsed []parsedInstanceRouteGroup
	var providerIDs []string
	seenProviders := map[string]struct{}{}
	for _, g := range groups {
		var members []domain.RouteMember
		if err := json.Unmarshal(g.MembersSnapshot, &members); err != nil {
			return tenantGatewayRouteIndex{}, fmt.Errorf("decode members of route group %s: %w", g.RouteGroupID, err)
		}
		for _, m := range members {
			if _, seen := seenProviders[m.ProviderID]; !seen {
				seenProviders[m.ProviderID] = struct{}{}
				providerIDs = append(providerIDs, m.ProviderID)
			}
		}
		parsed = append(parsed, parsedInstanceRouteGroup{row: g, members: members})
	}
	if len(providerIDs) == 0 {
		return tenantGatewayRouteIndex{}, nil
	}
	var (
		providers []sqlc.ListModelRouteProvidersRow
		entries   []sqlc.ListModelRouteCatalogEntriesRow
		accounts  []sqlc.ListModelRouteAccountsRow
	)
	if err := store.Batch(ctx, tx, q,
		func(bq *sqlc.Queries) (err error) {
			providers, err = bq.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: tenantID, ProviderIds: providerIDs})
			return err
		},
		func(bq *sqlc.Queries) (err error) {
			entries, err = bq.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: tenantID, ProviderIds: providerIDs})
			return err
		},
		func(bq *sqlc.Queries) (err error) {
			accounts, err = bq.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: tenantID, ProviderIds: providerIDs})
			return err
		},
	); err != nil {
		return tenantGatewayRouteIndex{}, err
	}
	catalog := newCatalogIndex(entries)
	withAccount := map[string]bool{}
	for _, a := range accounts {
		withAccount[a.ProviderID] = true
	}
	providerByID := map[string]sqlc.ListModelRouteProvidersRow{}
	for _, p := range providers {
		if p.Status == domain.GatewayStatusActive && (p.ProviderKind == domain.GatewayKindExternal || withAccount[p.ID]) {
			providerByID[p.ID] = p
		}
	}
	return tenantGatewayRouteIndex{parsed: parsed, providerByID: providerByID, catalog: catalog}, nil
}

func (idx tenantGatewayRouteIndex) servesProtocol(g parsedInstanceRouteGroup, client wire.Protocol) bool {
	return slices.ContainsFunc(g.members, func(m domain.RouteMember) bool {
		p, ok := idx.providerByID[m.ProviderID]
		if !ok || !projectScopesOverlap(g.row.AllowedProjectIds, p.AllowedProjectIds) {
			return false
		}
		if _, hasURL := gatewayProtocolURL(p, m.Protocol); !hasURL {
			return false
		}
		up := wire.Protocol(m.Protocol)
		_, servedByCatalog := idx.catalog.serves(m)
		return servedByCatalog && (up == client || translate.Supported(client, up))
	})
}

func tenantGatewayProtocols(ctx context.Context, q *sqlc.Queries, tenantID string) ([]string, error) {
	idx, err := loadTenantGatewayRouteIndex(ctx, q, tenantID)
	if err != nil || len(idx.parsed) == 0 {
		return nil, err
	}
	var out []string
	for _, proto := range instanceGatewayProtocols {
		client := wire.Protocol(proto)
		for _, g := range idx.parsed {
			if idx.servesProtocol(g, client) {
				out = append(out, proto)
				break
			}
		}
	}
	return out, nil
}

func tenantGatewayProviderTypes(ctx context.Context, q *sqlc.Queries, tenantID string) ([]string, error) {
	return tenantGatewayProviderTypesTx(ctx, nil, q, tenantID)
}

func tenantGatewayProviderTypesTx(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID string) ([]string, error) {
	idx, err := loadTenantGatewayRouteIndexTx(ctx, tx, q, tenantID)
	if err != nil || len(idx.parsed) == 0 {
		return nil, err
	}
	var out []string
	acpProtocols := []struct {
		client       wire.Protocol
		providerType string
	}{
		{wire.Protocol(adapter.GatewayAnthropic), "anthropic"},
		{wire.Protocol(adapter.GatewayChat), "openai"},
	}
	for _, g := range idx.parsed {
		for _, ap := range acpProtocols {
			if slices.Contains(out, ap.providerType) {
				continue
			}
			if idx.servesProtocol(g, ap.client) {
				out = append(out, ap.providerType)
			}
		}
	}
	return out, nil
}

func tenantAvailableModelProviderTypesFromPolicy(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID string, rawPolicy []byte) ([]string, error) {
	policy, err := domain.ParseSecurityPolicy(rawPolicy)
	if err != nil {
		return nil, err
	}
	if !policy.InstanceModelGateway {
		return q.ListTenantModelProviderTypes(ctx, tenantID)
	}
	return tenantGatewayProviderTypesTx(ctx, tx, q, tenantID)
}

func managedModelTypes(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]string, error) {
	rawPolicy, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
	if err != nil {
		return nil, err
	}
	policy, err := domain.ParseSecurityPolicy(rawPolicy)
	if err != nil {
		return nil, err
	}
	var out []string
	add := func(t string) {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if policy.AllModelEnvManaged() {
		return slices.Clone(domain.ModelProviderTypes), nil
	}
	if policy.InstanceModelGateway {
		routes, err := listInstanceGatewayRoutes(ctx, q, inst)
		if err != nil {
			return nil, err
		}
		for _, e := range routes.entries() {
			add(e.Type)
		}
		return out, nil
	}
	onPool, err := q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return nil, err
	}
	rows, err := q.ListModelProvidersWithKeys(ctx, inst.TenantID)
	if err != nil {
		return nil, err
	}
	directAllowed := policy.AllowDirectModelKeys && !onPool
	for _, r := range rows {
		if domain.ProjectAllowed(r.AllowedProjectIds, inst.ProjectID) && domain.ProjectAllowed(r.KeyAllowedProjectIds, inst.ProjectID) &&
			domain.ModelProviderDelivery(r.CredentialMode, true, directAllowed) == domain.DeliverSubstitute {
			add(r.Type)
		}
	}
	return out, nil
}

func withholdModelEnv(policy domain.SecurityPolicy, secrets []runtimeagent.Secret) []string {
	if !policy.AllModelEnvManaged() {
		return nil
	}
	var out []string
	for i := range secrets {
		if domain.ModelEnvType(secrets[i].EnvName) != "" {
			out = append(out, secrets[i].EnvName)
			secrets[i].EnvName = ""
		}
	}
	return out
}
