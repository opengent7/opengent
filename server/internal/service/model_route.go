package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var (
	_ gateway.ModelRouteResolver     = (*CredentialService)(nil)
	_ gateway.RouteRevisionFencer    = (*CredentialService)(nil)
	_ gateway.SubscriptionAccountOps = (*CredentialService)(nil)
)

func (s *CredentialService) WithPublishedRevisionFence(ctx context.Context, tenantID, routeGroupID, revisionID string, fn func() error) error {
	if tenantID == "" || routeGroupID == "" || revisionID == "" {
		return gateway.ErrRouteRevisionConflict
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		curRev, err := q.GetModelRouteGroupPublishedRevisionForShare(ctx, sqlc.GetModelRouteGroupPublishedRevisionForShareParams{
			TenantID: tenantID,
			ID:       routeGroupID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrRouteRevisionConflict
		}
		if err != nil {
			return err
		}
		if !curRev.Valid || curRev.String != revisionID {
			return gateway.ErrRouteRevisionConflict
		}
		return fn()
	})
}

func (s *CredentialService) ResolveModelRoute(ctx context.Context, caller gateway.Upstream, model string) (gateway.ModelRoute, error) {
	var out gateway.ModelRoute
	if caller.TenantID == "" || caller.ProjectID == "" || model == "" {
		return out, gateway.ErrModelRouteNotFound
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	cacheKey := modelRouteCacheKey{tenantID: caller.TenantID, projectID: caller.ProjectID, model: model}
	if s.cacheActive() {
		if cached, _, ok := s.getCachedRoute(cacheKey, s.now()); ok {
			return cached, nil
		}
	}
	type routeFlightResult struct {
		route     gateway.ModelRoute
		expiresAt time.Time
	}
	load := func(loadCtx context.Context, writeCache bool, genGlobal, genTenant uint64) (routeFlightResult, error) {
		startedAt := s.now()
		ttl := s.effectiveCacheTTL()
		expiresAt := startedAt.Add(ttl)
		var loaded gateway.ModelRoute
		err := s.store.WithScopeTx(loadCtx, store.Scope{TenantID: caller.TenantID, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			g, err := q.GetPublishedModelRoute(loadCtx, sqlc.GetPublishedModelRouteParams{TenantID: caller.TenantID, ModelSlug: model})
			if errors.Is(err, pgx.ErrNoRows) {
				return gateway.ErrModelRouteNotFound
			}
			if err != nil {
				return err
			}
			if !domain.ProjectAllowed(g.AllowedProjectIds, caller.ProjectID) {
				return gateway.ErrModelRouteNotFound
			}
			loaded, err = s.buildModelRoute(loadCtx, q, tx, caller, g.RouteGroupID, model, g.RevisionID, g.StrategySnapshot, g.MembersSnapshot)
			if err == nil {
				loaded.PIIMaskingOverride = domain.NormalizeRoutePIIOverride(g.PiiMaskingOverride)
			}
			return err
		})
		if err != nil {
			if !errors.Is(err, gateway.ErrModelRouteNotFound) {
				return routeFlightResult{}, fmt.Errorf("resolve model route: %w", err)
			}
			return routeFlightResult{}, err
		}
		if writeCache && ttl > 0 {
			s.putCachedRoute(cacheKey, loaded, expiresAt, s.now(), genGlobal, genTenant)
		}
		return routeFlightResult{route: loaded, expiresAt: expiresAt}, nil
	}
	if !s.cacheActive() {
		res, err := load(ctx, false, 0, 0)
		return res.route, err
	}
	genGlobal, genTenant := s.routeEpochs(caller.TenantID)
	sfKey := routeSingleflightKey(caller.TenantID, caller.ProjectID, model, genGlobal, genTenant)
	ch := s.routeSF.DoChan(sfKey, func() (any, error) {
		if !s.cacheActive() {
			return nil, errCacheBypassed
		}
		if curG, curT := s.routeEpochs(caller.TenantID); curG != genGlobal || curT != genTenant {
			return nil, errCacheEpochChanged
		}
		if cached, exp, ok := s.getCachedRoute(cacheKey, s.now()); ok {
			return routeFlightResult{route: cached, expiresAt: exp}, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), modelGatewayCacheFetchTimeout)
		defer cancel()
		return load(fetchCtx, true, genGlobal, genTenant)
	})
	select {
	case <-ctx.Done():
		return gateway.ModelRoute{}, ctx.Err()
	case r := <-ch:
		curG, curT := s.routeEpochs(caller.TenantID)
		stale := !s.cacheActive() || curG != genGlobal || curT != genTenant
		if r.Err != nil {
			if errors.Is(r.Err, errCacheBypassed) || errors.Is(r.Err, errCacheEpochChanged) || stale {
				res, err := load(ctx, false, 0, 0)
				return res.route, err
			}
			return gateway.ModelRoute{}, r.Err
		}
		res := r.Val.(routeFlightResult)
		if stale || !s.now().Before(res.expiresAt) {
			fresh, err := load(ctx, false, 0, 0)
			return fresh.route, err
		}
		return cloneModelRoute(res.route), nil
	}
}

type decodedModelRouteSpec struct {
	out         gateway.ModelRoute
	strategy    domain.RouteStrategySnapshot
	members     []domain.RouteMember
	providerIDs []string
}

type modelRouteSnapshotData struct {
	providers  []sqlc.ListModelRouteProvidersRow
	entries    []sqlc.ListModelRouteCatalogEntriesRow
	accounts   []sqlc.ListModelRouteAccountsRow
	plugins    map[string]string
	settings   domain.ModelGatewaySettings
	policy     domain.SecurityPolicy
	policyRows []sqlc.ModelGatewayPolicy
}

func decodeModelRouteSpec(groupID, modelSlug, revisionID string, strategyRaw, membersRaw []byte) (decodedModelRouteSpec, error) {
	var strategy domain.RouteStrategySnapshot
	var members []domain.RouteMember
	if err := json.Unmarshal(strategyRaw, &strategy); err != nil {
		return decodedModelRouteSpec{}, fmt.Errorf("decode strategy of revision %s: %w", revisionID, err)
	}
	if err := json.Unmarshal(membersRaw, &members); err != nil {
		return decodedModelRouteSpec{}, fmt.Errorf("decode members of revision %s: %w", revisionID, err)
	}
	out := gateway.ModelRoute{
		RouteGroupID: groupID, ModelSlug: modelSlug, RevisionID: revisionID, Strategy: strategy.Strategy,
		AffinityMode: strategy.EffectiveAffinity(), SinkMode: strategy.EffectiveSink(),
		FirstTokenTimeoutSec: strategy.FirstTokenTimeoutSec, PatienceSec: strategy.PatienceSec,
		BaseURLs:          map[string]*url.URL{},
		ProviderURLs:      map[string]map[wire.Protocol]gateway.ResolvedUpstreamURL{},
		ProviderUpdatedAt: map[string]time.Time{},
		AccountLimits:     map[string]domain.AccountLimits{},
		AccountMeta:       map[string]gateway.AccountRouteMeta{},
	}
	var providerIDs []string
	for _, m := range members {
		if !slices.Contains(providerIDs, m.ProviderID) {
			providerIDs = append(providerIDs, m.ProviderID)
		}
	}
	if strategy.ContentRouting != nil && strategy.ContentRouting.DecisionModel != nil {
		if dp := strategy.ContentRouting.DecisionModel.ProviderID; dp != "" && !slices.Contains(providerIDs, dp) {
			providerIDs = append(providerIDs, dp)
		}
	}
	return decodedModelRouteSpec{
		out:         out,
		strategy:    strategy,
		members:     members,
		providerIDs: providerIDs,
	}, nil
}

func (s *CredentialService) modelRouteReadSteps(ctx context.Context, tenantID string, providerIDs []string, data *modelRouteSnapshotData) []func(*sqlc.Queries) error {
	return []func(*sqlc.Queries) error{
		func(bq *sqlc.Queries) (err error) {
			data.providers, err = bq.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: tenantID, ProviderIds: providerIDs})
			return err
		},
		func(bq *sqlc.Queries) (err error) {
			data.entries, err = bq.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: tenantID, ProviderIds: providerIDs})
			return err
		},
		func(bq *sqlc.Queries) (err error) {
			data.accounts, err = bq.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: tenantID, ProviderIds: providerIDs})
			return err
		},
		func(bq *sqlc.Queries) (err error) {
			data.plugins, err = gatewayPluginStates(ctx, bq, tenantID, s.failedPlugins)
			return err
		},
		func(bq *sqlc.Queries) (err error) {
			data.settings, err = modelGatewaySettings(ctx, bq)
			return err
		},
		func(bq *sqlc.Queries) (err error) {
			data.policy, err = loadSecurityPolicy(ctx, bq, tenantID)
			return err
		},
		func(bq *sqlc.Queries) (err error) {
			data.policyRows, err = bq.ListEnabledModelGatewayPolicies(ctx, tenantID)
			return err
		},
	}
}

func collectModelRoutePluginIDs(providers []sqlc.ListModelRouteProvidersRow, projectID string, d129 domain.EffectiveModelGatewayD129) []string {
	if !d129.ProviderPlugins {
		return nil
	}
	var pluginIDs []string
	for _, p := range providers {
		if p.Status != domain.GatewayStatusActive || !domain.ProjectAllowed(p.AllowedProjectIds, projectID) {
			continue
		}
		if !domain.IsMagpiePluginProvider(p.UpstreamProvider) {
			continue
		}
		cfg, _ := domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
		if cfg.PluginID != "" && !slices.Contains(pluginIDs, cfg.PluginID) {
			pluginIDs = append(pluginIDs, cfg.PluginID)
		}
	}
	return pluginIDs
}

func loadModelRouteTenantPlugins(
	pluginIDs []string,
	fetch func(ids []string) ([]sqlc.ModelGatewayProviderPlugin, error),
) (map[string]sqlc.ModelGatewayProviderPlugin, error) {
	tenantPlugins := map[string]sqlc.ModelGatewayProviderPlugin{}
	if len(pluginIDs) == 0 {
		return tenantPlugins, nil
	}
	rows, err := fetch(pluginIDs)
	if err != nil {
		return nil, err
	}
	for _, pp := range rows {
		tenantPlugins[pp.ID] = pp
	}
	return tenantPlugins, nil
}

func assembleModelRoute(
	spec decodedModelRouteSpec,
	caller gateway.Upstream,
	data modelRouteSnapshotData,
	d129 domain.EffectiveModelGatewayD129,
	policies []domain.ModelGatewayPolicy,
	tenantPlugins map[string]sqlc.ModelGatewayProviderPlugin,
) gateway.ModelRoute {
	out := spec.out
	out.LoopGuard = data.policy.ModelGatewayLoopGuard
	out.StreamContinuation = data.policy.ModelGatewayStreamContinuation
	out.PIIMasking = data.policy.ModelGatewayPIIMasking
	out.PIIConfig = data.policy.ModelGatewayPIIConfig
	out.ContentRoutingEnabled = data.policy.ModelGatewayContentRouting
	out.ContentRouting = spec.strategy.ContentRouting
	out.D129 = d129
	out.Policies = policies

	usable := map[string]sqlc.ListModelRouteProvidersRow{}
	skipped := map[string]gateway.SkippedMember{}
	for _, p := range data.providers {
		if p.Status != domain.GatewayStatusActive || !domain.ProjectAllowed(p.AllowedProjectIds, caller.ProjectID) {
			continue
		}
		if reason := gatewayPluginReason(data.plugins, p.PluginKey); reason != "" {
			skipped[p.ID] = gateway.SkippedMember{ProviderID: p.ID, PluginKey: p.PluginKey, Reason: reason}
			continue
		}
		if domain.IsSubscriptionUpstreamProvider(p.UpstreamProvider) && !out.D129.SubscriptionProviders {
			skipped[p.ID] = gateway.SkippedMember{ProviderID: p.ID, PluginKey: p.PluginKey, Reason: "subscription_providers_disabled"}
			continue
		}
		var pluginOverride *sqlc.ModelGatewayProviderPlugin
		if domain.IsMagpiePluginProvider(p.UpstreamProvider) {
			if !out.D129.ProviderPlugins {
				skipped[p.ID] = gateway.SkippedMember{ProviderID: p.ID, PluginKey: p.PluginKey, Reason: "provider_plugins_disabled"}
				continue
			}
			cfg, _ := domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
			effSpec := cfg.PluginSpec
			if cfg.PluginID != "" {
				pp, ok := tenantPlugins[cfg.PluginID]
				if !ok || pp.Status == domain.ProviderPluginStatusDisabled {
					skipped[p.ID] = gateway.SkippedMember{ProviderID: p.ID, PluginKey: p.PluginKey, Reason: "provider_plugin_disabled"}
					continue
				}
				pluginOverride = &pp
				if pp.Spec != "" {
					effSpec = pp.Spec
				}
			}
			if !domain.MagpiePluginSpecAllowed(effSpec, data.settings.ProviderPluginAllowedSpecs) {
				skipped[p.ID] = gateway.SkippedMember{ProviderID: p.ID, PluginKey: p.PluginKey, Reason: "provider_plugin_not_allowed"}
				continue
			}
		}
		usable[p.ID] = p
		if p.UpdatedAt.Valid {
			out.ProviderUpdatedAt[p.ID] = p.UpdatedAt.Time
		}
		byProto := map[wire.Protocol]gateway.ResolvedUpstreamURL{}
		for _, wp := range wire.Protocols() {
			if u, ok := gatewayProtocolURLWithPlugin(p, string(wp), pluginOverride); ok {
				byProto[wp] = u
			}
		}
		if len(byProto) > 0 {
			out.ProviderURLs[p.ID] = byProto
		}
		hasPerProto := p.ProviderKind == domain.GatewayKindNative &&
			(strings.TrimSpace(p.ChatBaseUrl) != "" || strings.TrimSpace(p.ResponsesBaseUrl) != "" || strings.TrimSpace(p.AnthropicBaseUrl) != "" || strings.TrimSpace(p.GeminiBaseUrl) != "")
		if !hasPerProto {
			if base, ok := gatewayBaseURL(p); ok {
				out.BaseURLs[p.ID] = base
			}
		}
	}
	byProvider := map[string][]string{}
	quotasByProvider := map[string]map[string]route.AccountQuota{}
	for _, a := range data.accounts {
		byProvider[a.ProviderID] = append(byProvider[a.ProviderID], a.ID)
		if a.MaxConcurrency.Valid || a.MaxRpm.Valid {
			out.AccountLimits[a.ID] = domain.AccountLimits{MaxConcurrency: int4Ptr(a.MaxConcurrency), MaxRPM: int4Ptr(a.MaxRpm)}
		}
		out.AccountMeta[a.ID] = gateway.AccountRouteMeta{
			AuthKind:           a.AuthKind,
			ExternalAccountRef: a.ExternalAccountRef,
			TokenVersion:       a.TokenVersion,
			PlanType:           a.PlanType,
			TokenExpiresAt:     utcTimePtr(a.TokenExpiresAt),
		}
		if snap := domain.ParseSubscriptionQuotaSnapshot(a.QuotaSnapshot); snap != nil {
			if aq, ok := toRouteAccountQuota(snap); ok {
				if quotasByProvider[a.ProviderID] == nil {
					quotasByProvider[a.ProviderID] = map[string]route.AccountQuota{}
				}
				quotasByProvider[a.ProviderID][a.ID] = aq
			}
		} else if p, ok := usable[a.ProviderID]; ok && domain.IsSubscriptionUpstreamProvider(p.UpstreamProvider) {
			if quotasByProvider[a.ProviderID] == nil {
				quotasByProvider[a.ProviderID] = map[string]route.AccountQuota{}
			}
			quotasByProvider[a.ProviderID][a.ID] = route.AccountQuota{IsSubscription: true, FreeQuota: true}
		}
	}
	catalog := newCatalogIndex(data.entries)
	for i, m := range spec.members {
		if skip, ok := skipped[m.ProviderID]; ok {
			out.Skipped = append(out.Skipped, skip)
			continue
		}
		p, ok := usable[m.ProviderID]
		entry, served := catalog.serves(m)
		if !ok || !served {
			continue
		}
		priceSnap := entryPrice(entry, p.PriceRate, p.CountFree)
		pricePerM, cacheReadPerM, hasPrice := blendedPricePerMillion(priceSnap)
		var ctxTokens int64
		if entry.ContextTokens.Valid && entry.ContextTokens.Int32 > 0 {
			ctxTokens = int64(entry.ContextTokens.Int32)
		}
		member := route.Member{
			SnapshotIndex: i, HasSnapshotIndex: true,
			ProviderID: m.ProviderID, PluginKey: p.PluginKey, Conversion: p.Conversion, Protocol: wire.Protocol(m.Protocol), BackendModel: m.BackendModel,
			Priority: m.Priority, Weight: m.Weight, Accounts: byProvider[m.ProviderID],
			AccountQuotas:   quotasByProvider[m.ProviderID],
			UseFirst:        p.UseFirst,
			NoStandIn:       p.NoStandIn,
			EffortRoundDown: domain.EffectiveEffortRounding(data.settings.EffortRounding, p.EffortRounding) == domain.EffortRoundDown,
			ContextTokens:   ctxTokens, PricePerMillion: pricePerM, CacheReadPricePerMillion: cacheReadPerM, HasPrice: hasPrice,
			ReasoningEffort: m.ReasoningEffort,
		}
		if p.ProviderKind == domain.GatewayKindExternal {
			member.Accounts, member.ConnectionCredential = nil, true
			member.SingleUpstreamAccount = p.SingleUpstreamAccount && domain.SingleUpstreamAccountPlugin(p.PluginKey)
		}
		out.Members = append(out.Members, member)
		out.MemberIndexes = append(out.MemberIndexes, i)
		out.Prices = append(out.Prices, priceSnap)
	}
	if out.ContentRoutingEnabled && spec.strategy.ContentRouting != nil && spec.strategy.ContentRouting.DecisionModel != nil {
		dm := spec.strategy.ContentRouting.DecisionModel
		if p, ok := usable[dm.ProviderID]; ok && p.ProviderKind == domain.GatewayKindNative && p.PluginKey == domain.GatewayPluginOpenGent {
			dmURL, hasDMURL := gatewayProtocolURL(p, dm.Protocol)
			if entry, served := catalog.serves(domain.RouteMember{
				ProviderID: dm.ProviderID, BackendModel: dm.BackendModel, Protocol: dm.Protocol,
			}); served && len(byProvider[dm.ProviderID]) > 0 && hasDMURL {
				out.DecisionTarget = &gateway.DecisionTarget{
					ProviderID:       dm.ProviderID,
					BaseURL:          dmURL.URL,
					PathStyle:        dmURL.PathStyle,
					AuthHeader:       dmURL.AuthHeader,
					Protocol:         wire.Protocol(dm.Protocol),
					BackendModel:     dm.BackendModel,
					UpstreamProvider: dmURL.UpstreamProvider,
					CloudConfig:      dmURL.CloudConfig,
					PluginDefaultURL: dmURL.PluginDefaultURL,
					Accounts:         byProvider[dm.ProviderID],
					TimeoutMS:        dm.TimeoutMS,
					Hints:            dm.Hints,
					Price:            entryPrice(entry, p.PriceRate, p.CountFree),
				}
			}
		}
	}
	return out
}

func (s *CredentialService) buildModelRoute(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, caller gateway.Upstream, groupID, modelSlug, revisionID string,
	strategyRaw, membersRaw []byte,
) (gateway.ModelRoute, error) {
	spec, err := decodeModelRouteSpec(groupID, modelSlug, revisionID, strategyRaw, membersRaw)
	if err != nil || len(spec.providerIDs) == 0 {
		return spec.out, err
	}
	var data modelRouteSnapshotData
	if err := store.Batch(ctx, tx, q, s.modelRouteReadSteps(ctx, caller.TenantID, spec.providerIDs, &data)...); err != nil {
		return spec.out, err
	}
	d129 := domain.ComputeEffectiveModelGatewayD129(data.settings, data.policy.ModelGatewayD129Switches)
	policies, err := decodeModelGatewayPolicies(data.policyRows)
	if err != nil {
		return spec.out, err
	}
	tenantPlugins, err := loadModelRouteTenantPlugins(collectModelRoutePluginIDs(data.providers, caller.ProjectID, d129),
		func(ids []string) ([]sqlc.ModelGatewayProviderPlugin, error) {
			return q.ListTenantProviderPluginsByIDs(ctx, sqlc.ListTenantProviderPluginsByIDsParams{TenantID: caller.TenantID, Ids: ids})
		})
	if err != nil {
		return spec.out, err
	}
	return assembleModelRoute(spec, caller, data, d129, policies, tenantPlugins), nil
}

func (s *CredentialService) buildContinuationRouteReadBatch(
	ctx context.Context,
	caller gateway.Upstream,
	requestedModel string,
	b gateway.ContinuationBinding,
	strategyRaw, membersRaw []byte,
	liveNow func() time.Time,
) (gateway.ModelRoute, error) {
	spec, err := decodeModelRouteSpec(b.RouteGroupID, "", b.RevisionID, strategyRaw, membersRaw)
	if err != nil {
		return spec.out, err
	}
	if len(spec.providerIDs) == 0 {
		if liveNow != nil && !b.ExpiresAt.IsZero() && !domain.ContinuationLive(b.ExpiresAt, liveNow()) {
			return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
		}
		return spec.out, nil
	}
	var (
		data       modelRouteSnapshotData
		liveGroup  sqlc.ModelRouteGroup
		groupFound bool
	)
	steps := append(
		s.modelRouteReadSteps(ctx, caller.TenantID, spec.providerIDs, &data),
		func(bq *sqlc.Queries) error {
			var err error
			liveGroup, err = bq.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: caller.TenantID, ID: b.RouteGroupID})
			if errors.Is(err, pgx.ErrNoRows) {
				groupFound = false
				return nil
			}
			if err != nil {
				return err
			}
			groupFound = true
			return nil
		},
	)
	batchScope := store.Scope{TenantID: caller.TenantID, ReadOnly: true, RepeatableRead: true}
	if err := withScopeReadBatch(ctx, s.store, batchScope, steps...); err != nil {
		return spec.out, err
	}
	if liveNow != nil && !b.ExpiresAt.IsZero() && !domain.ContinuationLive(b.ExpiresAt, liveNow()) {
		return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
	}
	if !groupFound || liveGroup.Status != domain.RouteGroupPublished || !domain.ProjectAllowed(liveGroup.AllowedProjectIds, caller.ProjectID) {
		return gateway.ModelRoute{}, gateway.ErrContinuationRevoked
	}
	if liveGroup.ModelSlug != requestedModel && !data.policy.IgnoreContinuationModelMismatch() {
		return gateway.ModelRoute{}, gateway.ErrContinuationModelMismatch
	}
	spec.out.ModelSlug = liveGroup.ModelSlug
	d129 := domain.ComputeEffectiveModelGatewayD129(data.settings, data.policy.ModelGatewayD129Switches)
	policies, err := decodeModelGatewayPolicies(data.policyRows)
	if err != nil {
		return spec.out, err
	}
	pluginIDs := collectModelRoutePluginIDs(data.providers, caller.ProjectID, d129)
	tenantPlugins, err := loadModelRouteTenantPlugins(pluginIDs,
		func(ids []string) ([]sqlc.ModelGatewayProviderPlugin, error) {
			var rows []sqlc.ModelGatewayProviderPlugin
			err := withScopeReadBatch(ctx, s.store, batchScope, func(q *sqlc.Queries) error {
				var err error
				rows, err = q.ListTenantProviderPluginsByIDs(ctx, sqlc.ListTenantProviderPluginsByIDsParams{TenantID: caller.TenantID, Ids: ids})
				return err
			})
			return rows, err
		})
	if err != nil {
		return spec.out, err
	}
	if len(pluginIDs) > 0 && liveNow != nil && !b.ExpiresAt.IsZero() && !domain.ContinuationLive(b.ExpiresAt, liveNow()) {
		return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
	}
	out := assembleModelRoute(spec, caller, data, d129, policies, tenantPlugins)
	out.PIIMaskingOverride = domain.NormalizeRoutePIIOverride(liveGroup.PiiMaskingOverride)
	return out, nil
}

type catalogKey struct {
	providerID   string
	backendModel string
}

type catalogIndex struct {
	entries  []sqlc.ListModelRouteCatalogEntriesRow
	first    map[catalogKey]int
	overflow map[catalogKey][]int
}

func newCatalogIndex(entries []sqlc.ListModelRouteCatalogEntriesRow) catalogIndex {
	first := make(map[catalogKey]int, len(entries))
	var overflow map[catalogKey][]int
	for i := range entries {
		k := catalogKey{providerID: entries[i].ProviderID, backendModel: entries[i].BackendModel}
		if _, exists := first[k]; !exists {
			first[k] = i
			continue
		}
		if overflow == nil {
			overflow = make(map[catalogKey][]int)
		}
		overflow[k] = append(overflow[k], i)
	}
	return catalogIndex{entries: entries, first: first, overflow: overflow}
}

func (c catalogIndex) serves(m domain.RouteMember) (sqlc.ListModelRouteCatalogEntriesRow, bool) {
	k := catalogKey{providerID: m.ProviderID, backendModel: m.BackendModel}
	i, ok := c.first[k]
	if !ok {
		return sqlc.ListModelRouteCatalogEntriesRow{}, false
	}
	if e := c.entries[i]; e.BackendRouteRef == m.BackendRouteRef && slices.Contains(e.Protocols, m.Protocol) {
		return e, true
	}
	for _, j := range c.overflow[k] {
		if e := c.entries[j]; e.BackendRouteRef == m.BackendRouteRef && slices.Contains(e.Protocols, m.Protocol) {
			return e, true
		}
	}
	return sqlc.ListModelRouteCatalogEntriesRow{}, false
}

func catalogServes(entries []sqlc.ListModelRouteCatalogEntriesRow, m domain.RouteMember) (sqlc.ListModelRouteCatalogEntriesRow, bool) {
	for _, e := range entries {
		if e.ProviderID == m.ProviderID && e.BackendModel == m.BackendModel && e.BackendRouteRef == m.BackendRouteRef &&
			slices.Contains(e.Protocols, m.Protocol) {
			return e, true
		}
	}
	return sqlc.ListModelRouteCatalogEntriesRow{}, false
}

func entryPrice(e sqlc.ListModelRouteCatalogEntriesRow, priceRate pgtype.Numeric, countFree bool) *gateway.ModelPriceSnapshot {
	if countFree {
		return &gateway.ModelPriceSnapshot{CatalogEntryID: e.ID, Price: domain.ZeroModelPrice()}
	}
	price, ok := decodePrice(e.PriceSnapshot)
	if !ok {
		return nil
	}
	rate := numericToPriceRate(priceRate)
	return &gateway.ModelPriceSnapshot{CatalogEntryID: e.ID, Price: price.Scale(rate, false)}
}

func decodePrice(raw []byte) (domain.ModelPrice, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return domain.ModelPrice{}, false
	}
	var p domain.ModelPrice
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, false
	}
	p, err := p.Normalize()
	return p, err == nil
}

func blendedPricePerMillion(s *gateway.ModelPriceSnapshot) (float64, float64, bool) {
	if s == nil {
		return 0, 0, false
	}
	in, err1 := strconv.ParseFloat(s.Price.InputPerMTok, 64)
	out, err2 := strconv.ParseFloat(s.Price.OutputPerMTok, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	var cacheRead float64
	if s.Price.CacheReadPerMTok != "" {
		if v, err := strconv.ParseFloat(s.Price.CacheReadPerMTok, 64); err == nil && v >= 0 {
			cacheRead = v
		}
	}
	return in + out, cacheRead, true
}

func gatewayProtocolURL(p sqlc.ListModelRouteProvidersRow, proto string) (gateway.ResolvedUpstreamURL, bool) {
	return gatewayProtocolURLWithPlugin(p, proto, nil)
}

func mergeMagpiePluginConfig(cfg domain.UpstreamCloudConfig, pp *sqlc.ModelGatewayProviderPlugin) domain.UpstreamCloudConfig {
	if pp == nil {
		return cfg
	}
	if pp.Spec != "" {
		cfg.PluginSpec = pp.Spec
	}
	if pp.ProviderID != "" {
		cfg.PluginProviderID = pp.ProviderID
	}
	if pp.DefaultNpm != "" && cfg.PluginNPM == "" {
		cfg.PluginNPM = pp.DefaultNpm
	}
	if pp.ResolvedVersion != "" {
		cfg.PluginVersion = pp.ResolvedVersion
	}
	if pp.PackageDigest != "" {
		cfg.PluginDigest = pp.PackageDigest
	}
	var baseOpts map[string]bool
	if len(pp.PluginOptions) > 0 {
		_ = json.Unmarshal(pp.PluginOptions, &baseOpts)
	}
	if len(baseOpts) > 0 || len(cfg.PluginOptions) > 0 {
		merged := make(map[string]bool, len(baseOpts)+len(cfg.PluginOptions))
		for k, v := range baseOpts {
			merged[k] = v
		}
		for k, v := range cfg.PluginOptions {
			merged[k] = v
		}
		cfg.PluginOptions = merged
	}
	return cfg
}

func gatewayProtocolURLWithPlugin(p sqlc.ListModelRouteProvidersRow, proto string, pp *sqlc.ModelGatewayProviderPlugin) (gateway.ResolvedUpstreamURL, bool) {
	if p.ProviderKind == domain.GatewayKindExternal {
		u, err := url.Parse(p.InferenceBaseUrl)
		if p.InferenceBaseUrl == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return gateway.ResolvedUpstreamURL{}, false
		}
		return gateway.ResolvedUpstreamURL{URL: u}, true
	}
	if p.PluginKey != domain.GatewayPluginOpenGent {
		return gateway.ResolvedUpstreamURL{}, false
	}
	cloudCfg, _ := domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
	if domain.IsMagpiePluginProvider(p.UpstreamProvider) {
		cloudCfg = mergeMagpiePluginConfig(cloudCfg, pp)
	}
	resolved, ok := domain.ResolveNativeProviderURLWithGemini(
		p.UpstreamProvider, cloudCfg, p.UpstreamBaseUrl, p.ChatBaseUrl, p.ResponsesBaseUrl, p.AnthropicBaseUrl, p.GeminiBaseUrl, proto,
	)
	if !ok {
		return gateway.ResolvedUpstreamURL{}, false
	}
	isPluginDefault := domain.IsMagpiePluginProvider(p.UpstreamProvider) && resolved.Raw == domain.MagpiePluginSentinelBaseURL
	if isPluginDefault && pp != nil && strings.TrimSpace(pp.DefaultApiUrl) != "" {
		resolved.Raw = strings.TrimSpace(pp.DefaultApiUrl)
	}
	u, err := url.Parse(resolved.Raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return gateway.ResolvedUpstreamURL{}, false
	}
	return gateway.ResolvedUpstreamURL{
		URL: u, PathStyle: resolved.PathStyle, AuthHeader: p.AuthHeader,
		UpstreamProvider: p.UpstreamProvider, CloudConfig: cloudCfg, PluginDefaultURL: isPluginDefault,
	}, true
}

func gatewayBaseURL(p sqlc.ListModelRouteProvidersRow) (*url.URL, bool) {
	if p.ProviderKind == domain.GatewayKindExternal {
		u, err := url.Parse(p.InferenceBaseUrl)
		if p.InferenceBaseUrl == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, false
		}
		return u, true
	}
	for _, proto := range []string{string(probeProtocol(p)), domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolAnthropic, domain.GatewayProtocolGemini} {
		if proto == "" {
			continue
		}
		if res, ok := gatewayProtocolURL(p, proto); ok {
			return res.URL, true
		}
	}
	return nil, false
}

func (s *CredentialService) ModelCredential(ctx context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error) {
	return s.ModelCredentialAtVersion(ctx, tenantID, providerID, accountID, time.Time{})
}

var _ gateway.ModelAtomicProbeResolver = (*CredentialService)(nil)

func (s *CredentialService) ModelCredentialAtVersion(ctx context.Context, tenantID, providerID, accountID string, expectedUpdatedAt time.Time) (modelgateway.Credential, error) {
	if err := ctx.Err(); err != nil {
		return modelgateway.Credential{}, err
	}
	cacheKey := modelCredCacheKey{
		tenantID:        tenantID,
		providerID:      providerID,
		accountID:       accountID,
		hasExpectedTime: !expectedUpdatedAt.IsZero(),
	}
	if cacheKey.hasExpectedTime {
		cacheKey.expectedUnixNS = expectedUpdatedAt.UTC().UnixNano()
	}
	if s.cacheActive() {
		if val, boundDest, secretID, secretUpdatedAt, providerUpdated, _, ok := s.getCachedCred(cacheKey, s.now()); ok {
			if !expectedUpdatedAt.IsZero() && !providerUpdated.Equal(expectedUpdatedAt) {
				s.InvalidateCredential(tenantID, providerID, accountID)
				return modelgateway.Credential{}, gateway.ErrCredentialDenied
			}
			return modelgateway.Credential{
				Value:            val,
				BoundDestination: boundDest,
				SecretID:         secretID,
				SecretUpdatedAt:  secretUpdatedAt,
			}, nil
		}
	}
	type credFlightResult struct {
		cred      modelgateway.Credential
		expiresAt time.Time
	}
	load := func(loadCtx context.Context, writeCache bool, genGlobal, genTenant uint64) (credFlightResult, error) {
		startedAt := s.now()
		ttl := s.effectiveCacheTTL()
		expiresAt := startedAt.Add(ttl)
		var row sqlc.GetModelGatewayAccountCredentialRow
		err := withScopeReadBatch(loadCtx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			if accountID == "" {
				c, err := q.GetModelGatewayConnectionCredential(loadCtx, sqlc.GetModelGatewayConnectionCredentialParams{
					TenantID: tenantID, ProviderID: providerID,
				})
				if err != nil {
					return err
				}
				row.SecretID = c.SecretID
				row.ValueEnc = c.ValueEnc
				row.BoundDestination = c.BoundDestination
				row.AadVersion = c.AadVersion
				row.UpdatedAt = c.UpdatedAt
				return nil
			}
			got, err := q.GetModelGatewayAccountCredential(loadCtx, sqlc.GetModelGatewayAccountCredentialParams{
				TenantID: tenantID, ProviderID: providerID, AccountID: accountID,
			})
			if err != nil {
				return err
			}
			row = got
			return nil
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return credFlightResult{}, gateway.ErrCredentialDenied
		}
		if err != nil {
			return credFlightResult{}, fmt.Errorf("load credential of %s/%s: %w", providerID, accountID, err)
		}
		if !expectedUpdatedAt.IsZero() && (!row.UpdatedAt.Valid || !row.UpdatedAt.Time.Equal(expectedUpdatedAt)) {
			return credFlightResult{}, gateway.ErrCredentialDenied
		}
		key, err := openSecretValue(s.box, tenantID, row.SecretID, row.ValueEnc, row.BoundDestination, row.AadVersion)
		if err != nil {
			return credFlightResult{}, fmt.Errorf("decrypt credential of %s/%s: %w", providerID, accountID, err)
		}
		defer clear(key)
		if writeCache && ttl > 0 {
			s.putCachedCred(cacheKey, key, row.BoundDestination, row.SecretID, row.SecretUpdatedAt.Time, row.UpdatedAt.Time, expiresAt, s.now(), genGlobal, genTenant)
		}
		return credFlightResult{
			cred: modelgateway.Credential{
				Value:            string(key),
				BoundDestination: row.BoundDestination,
				SecretID:         row.SecretID,
				SecretUpdatedAt:  row.SecretUpdatedAt.Time,
			},
			expiresAt: expiresAt,
		}, nil
	}
	if !s.cacheActive() {
		res, err := load(ctx, false, 0, 0)
		return res.cred, err
	}
	genGlobal, genTenant := s.epochs(tenantID)
	sfKey := credSingleflightKey(cacheKey, genGlobal, genTenant)
	ch := s.credSF.DoChan(sfKey, func() (any, error) {
		if !s.cacheActive() {
			return nil, errCacheBypassed
		}
		if curG, curT := s.epochs(tenantID); curG != genGlobal || curT != genTenant {
			return nil, errCacheEpochChanged
		}
		if val, boundDest, secretID, secretUpdatedAt, providerUpdated, exp, ok := s.getCachedCred(cacheKey, s.now()); ok {
			if !expectedUpdatedAt.IsZero() && !providerUpdated.Equal(expectedUpdatedAt) {
				s.InvalidateCredential(tenantID, providerID, accountID)
				return credFlightResult{}, gateway.ErrCredentialDenied
			}
			return credFlightResult{
				cred: modelgateway.Credential{
					Value:            val,
					BoundDestination: boundDest,
					SecretID:         secretID,
					SecretUpdatedAt:  secretUpdatedAt,
				},
				expiresAt: exp,
			}, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), modelGatewayCacheFetchTimeout)
		defer cancel()
		return load(fetchCtx, true, genGlobal, genTenant)
	})
	select {
	case <-ctx.Done():
		return modelgateway.Credential{}, ctx.Err()
	case r := <-ch:
		curG, curT := s.epochs(tenantID)
		stale := !s.cacheActive() || curG != genGlobal || curT != genTenant
		if r.Err != nil {
			if errors.Is(r.Err, errCacheBypassed) || errors.Is(r.Err, errCacheEpochChanged) || stale {
				res, err := load(ctx, false, 0, 0)
				return res.cred, err
			}
			return modelgateway.Credential{}, r.Err
		}
		res := r.Val.(credFlightResult)
		if stale || !s.now().Before(res.expiresAt) {
			fresh, err := load(ctx, false, 0, 0)
			return fresh.cred, err
		}
		return res.cred, nil
	}
}

var _ gateway.ModelConnectionResolver = (*CredentialService)(nil)

func (s *CredentialService) ModelConnectionProbe(ctx context.Context, tenantID, providerID string) (gateway.ModelConnectionProbe, error) {
	var out gateway.ModelConnectionProbe
	if tenantID == "" || providerID == "" {
		return out, gateway.ErrModelConnectionNotFound
	}
	scope := store.Scope{TenantID: tenantID, ReadOnly: true}

	var rows []sqlc.ListModelRouteProvidersRow
	if err := withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
		got, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{
			TenantID:    tenantID,
			ProviderIds: []string{providerID},
		})
		if err != nil {
			return err
		}
		rows = got
		return nil
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ModelConnectionProbe{}, gateway.ErrModelConnectionNotFound
		}
		return gateway.ModelConnectionProbe{}, fmt.Errorf("load model gateway connection %s: %w", providerID, err)
	}
	if len(rows) == 0 {
		return gateway.ModelConnectionProbe{}, gateway.ErrModelConnectionNotFound
	}

	p := rows[0]
	proto := probeProtocol(p)
	cloudCfg, _ := domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
	isSubscription := domain.IsSubscriptionUpstreamProvider(p.UpstreamProvider)
	isMagpie := domain.IsMagpiePluginProvider(p.UpstreamProvider)
	needSwitches := isSubscription || isMagpie
	needTenantPlugin := isMagpie && cloudCfg.PluginID != ""
	isExternal := p.ProviderKind == domain.GatewayKindExternal

	var (
		plugins         map[string]string
		plat            domain.ModelGatewaySettings
		secPol          domain.SecurityPolicy
		tenantPlugin    sqlc.ModelGatewayProviderPlugin
		hasTenantPlugin bool
		accounts        []sqlc.ListModelRouteAccountsRow
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 5)
	steps = append(steps, func(q *sqlc.Queries) error {
		got, err := gatewayPluginStates(ctx, q, tenantID, s.failedPlugins)
		if err != nil {
			return err
		}
		plugins = got
		return nil
	})
	if needSwitches {
		steps = append(steps,
			func(q *sqlc.Queries) error {
				got, err := modelGatewaySettings(ctx, q)
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return nil
					}
					return err
				}
				plat = got
				return nil
			},
			func(q *sqlc.Queries) error {
				got, err := q.GetTenantSecurityPolicy(ctx, tenantID)
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return nil
					}
					return fmt.Errorf("load security policy of %s: %w", tenantID, err)
				}
				secPol, _ = domain.ParseSecurityPolicy(got)
				return nil
			},
		)
	}
	if needTenantPlugin {
		steps = append(steps, func(q *sqlc.Queries) error {
			got, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{
				TenantID: tenantID,
				ID:       cloudCfg.PluginID,
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				return err
			}
			tenantPlugin = got
			hasTenantPlugin = true
			return nil
		})
	}
	if !isExternal {
		steps = append(steps, func(q *sqlc.Queries) error {
			got, err := q.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{
				TenantID:    tenantID,
				ProviderIds: []string{providerID},
			})
			if err != nil {
				return err
			}
			accounts = got
			return nil
		})
	}

	if err := withScopeReadBatch(ctx, s.store, scope, steps...); err != nil {
		return gateway.ModelConnectionProbe{}, fmt.Errorf("load model gateway connection %s: %w", providerID, err)
	}

	active := p.Status == domain.GatewayStatusActive && gatewayPluginReason(plugins, p.PluginKey) == ""
	if isSubscription {
		d129 := domain.ComputeEffectiveModelGatewayD129(plat, secPol.ModelGatewayD129Switches)
		if !d129.SubscriptionProviders {
			active = false
		}
	}
	var pluginOverride *sqlc.ModelGatewayProviderPlugin
	if isMagpie {
		d129 := domain.ComputeEffectiveModelGatewayD129(plat, secPol.ModelGatewayD129Switches)
		if !d129.ProviderPlugins {
			active = false
		}
		if cloudCfg.PluginID != "" {
			if !hasTenantPlugin || tenantPlugin.Status == domain.ProviderPluginStatusDisabled {
				active = false
			} else {
				pp := tenantPlugin
				pluginOverride = &pp
				cloudCfg = mergeMagpiePluginConfig(cloudCfg, &pp)
			}
		}
		if !domain.MagpiePluginSpecAllowed(cloudCfg.PluginSpec, plat.ProviderPluginAllowedSpecs) {
			active = false
		}
	}
	out = gateway.ModelConnectionProbe{
		PluginKey: p.PluginKey, External: isExternal,
		Active:              active,
		ProviderUpdatedAt:   p.UpdatedAt.Time,
		Protocol:            proto,
		AuthHeader:          p.AuthHeader,
		ModelsURL:           p.ModelsUrl,
		BaseAPI:             p.BaseApi,
		UpstreamProvider:    p.UpstreamProvider,
		CloudConfig:         cloudCfg,
		ChatBaseURL:         p.ChatBaseUrl,
		ResponsesBaseURL:    p.ResponsesBaseUrl,
		AnthropicBaseURL:    p.AnthropicBaseUrl,
		GeminiBaseURL:       p.GeminiBaseUrl,
		FetchModelsDisabled: !p.FetchModels,
		ManagementScope: domain.ManagementScopeState{
			Scope: p.ManagementScope, Result: p.ManagementResult, DedicatedAllowed: p.DedicatedAllowed, Attested: p.DedicatedAttested,
		}.Effective(),
	}
	if p.ManagementScope != domain.GatewayManagementScopeNone {
		out.RequestedManagementScope = p.ManagementScope
	}
	hasPerProto := p.ProviderKind == domain.GatewayKindNative &&
		(strings.TrimSpace(p.ChatBaseUrl) != "" || strings.TrimSpace(p.ResponsesBaseUrl) != "" || strings.TrimSpace(p.AnthropicBaseUrl) != "" || strings.TrimSpace(p.GeminiBaseUrl) != "")
	if res, ok := gatewayProtocolURLWithPlugin(p, string(proto), pluginOverride); ok {
		out.BaseURL, out.PathStyle, out.PluginDefaultURL = res.URL, res.PathStyle, res.PluginDefaultURL
	} else if !hasPerProto {
		if base, ok := gatewayBaseURL(p); ok {
			out.BaseURL = base
		}
	}
	if !isExternal && len(accounts) > 0 {
		out.AccountID = accounts[0].ID
		out.ExternalAccountRef = accounts[0].ExternalAccountRef
		out.TokenVersion = accounts[0].TokenVersion
		out.PlanType = accounts[0].PlanType
	}
	return out, nil
}

func probeProtocol(p sqlc.ListModelRouteProvidersRow) wire.Protocol {
	if p.ProviderKind == domain.GatewayKindExternal {
		return ""
	}
	return wire.Protocol(domain.DefaultCatalogProtocolWithGemini(p.BaseApi, p.UpstreamProvider, p.ChatBaseUrl, p.ResponsesBaseUrl, p.AnthropicBaseUrl, p.GeminiBaseUrl))
}

var _ gateway.ModelCredentialUpdater = (*CredentialService)(nil)

func validatePluginAuthJSON(raw []byte) error {
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed) == 0 {
		return errors.New("refreshed plugin credential must be a JSON object")
	}
	typ, _ := parsed["type"].(string)
	switch typ {
	case "oauth":
		access, _ := parsed["access"].(string)
		if strings.TrimSpace(access) == "" {
			return errors.New("refreshed oauth credential missing access token")
		}
	case "api":
		key, _ := parsed["key"].(string)
		if strings.TrimSpace(key) == "" {
			return errors.New("refreshed api credential missing key")
		}
	default:
		return errors.New("refreshed plugin credential has unsupported type")
	}
	return nil
}

func (s *CredentialService) UpdateModelAccountCredential(ctx context.Context, tenantID, providerID, accountID string, cas gateway.AccountCredentialCAS, updatedJSON []byte) error {
	if tenantID == "" || providerID == "" || accountID == "" || len(updatedJSON) == 0 {
		return nil
	}
	if cas.SecretID == "" || cas.SecretUpdatedAt.IsZero() {
		return errors.New("refreshed plugin credential missing CAS snapshot")
	}
	if err := validatePluginAuthJSON(updatedJSON); err != nil {
		return err
	}
	payload := append([]byte(nil), updatedJSON...)
	defer clear(payload)
	key := tenantID + "|" + providerID + "|" + accountID
	unlock := s.lockAccountCred(key)
	defer unlock()

	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := s.store.WithScopeTx(rctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		row, err := q.GetModelGatewayAccountCredential(rctx, sqlc.GetModelGatewayAccountCredentialParams{
			TenantID: tenantID, ProviderID: providerID, AccountID: accountID,
		})
		if err != nil {
			return err
		}
		if row.SecretID != cas.SecretID || row.BoundDestination != cas.BoundDestination ||
			!row.SecretUpdatedAt.Valid || !row.SecretUpdatedAt.Time.Equal(cas.SecretUpdatedAt) {
			return errors.New("stale plugin credential refresh discarded due to concurrent credential rotation")
		}
		sealed, aadVer, err := sealSecretForDestination(s.box, tenantID, row.SecretID, string(payload), row.BoundDestination)
		if err != nil {
			return err
		}
		l4 := extractAuthLast4(payload)
		updatedRows, err := q.UpdateSecretCAS(rctx, sqlc.UpdateSecretCASParams{
			TenantID:                 tenantID,
			ID:                       row.SecretID,
			ValueEnc:                 sealed,
			Last4:                    pgtype.Text{String: l4, Valid: l4 != ""},
			AadVersion:               aadVer,
			ExpectedBoundDestination: cas.BoundDestination,
			ExpectedUpdatedAt:        ts(cas.SecretUpdatedAt),
		})
		if err != nil {
			return err
		}
		if updatedRows == 0 {
			return errors.New("stale plugin credential refresh discarded due to concurrent secret update")
		}
		if s.audit != nil {
			if err := s.audit.Record(rctx, q, audit.Entry{
				TenantID:     tenantID,
				ActorType:    audit.ActorSystem,
				ActorID:      "model-gateway",
				Action:       "refreshModelAccountCredential",
				ResourceType: "model_gateway_account",
				ResourceID:   accountID,
				Params:       map[string]any{"provider_id": providerID, "last4": l4},
			}); err != nil {
				return err
			}
		}
		return notifyModelGatewayConfigChangedTx(rctx, tx, tenantID)
	})
	if err == nil {
		s.InvalidateCredential(tenantID, providerID, accountID)
		invalidateModelGatewayCache(tenantID)
	}
	return err
}

var _ gateway.ModelManagementResolver = (*CredentialService)(nil)

func (s *CredentialService) ModelManagementCredential(ctx context.Context, tenantID, providerID string) (gateway.ManagementCredential, error) {
	return s.managementCredential(ctx, tenantID, providerID, func(q *sqlc.Queries) (sqlc.GetModelGatewayManagementCredentialRow, error) {
		return q.GetModelGatewayManagementCredential(ctx, sqlc.GetModelGatewayManagementCredentialParams{TenantID: tenantID, ProviderID: providerID})
	})
}

var _ gateway.ModelCleanupResolver = (*CredentialService)(nil)

func (s *CredentialService) ModelCleanupCredential(ctx context.Context, tenantID, providerID string) (gateway.ManagementCredential, error) {
	return s.managementCredential(ctx, tenantID, providerID, func(q *sqlc.Queries) (sqlc.GetModelGatewayManagementCredentialRow, error) {
		row, err := q.GetModelGatewayCleanupCredential(ctx, sqlc.GetModelGatewayCleanupCredentialParams{TenantID: tenantID, ProviderID: providerID})
		return sqlc.GetModelGatewayManagementCredentialRow(row), err
	})
}

func (s *CredentialService) managementCredential(ctx context.Context, tenantID, providerID string,
	load func(*sqlc.Queries) (sqlc.GetModelGatewayManagementCredentialRow, error),
) (gateway.ManagementCredential, error) {
	var row sqlc.GetModelGatewayManagementCredentialRow
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		row, err = load(q)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.ManagementCredential{}, gateway.ErrManagementNotConfigured
	}
	if err != nil {
		return gateway.ManagementCredential{}, fmt.Errorf("load management credential of %s: %w", providerID, err)
	}
	base, err := url.Parse(row.ManagementBaseUrl)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return gateway.ManagementCredential{}, gateway.ErrManagementNotConfigured
	}
	if !domain.BoundDestinationAllowsURL(row.BoundDestination, row.ManagementBaseUrl, false) {
		return gateway.ManagementCredential{}, gateway.ErrManagementNotConfigured
	}
	key, err := openSecretValue(s.box, tenantID, row.SecretID, row.ValueEnc, row.BoundDestination, row.AadVersion)
	if err != nil {
		return gateway.ManagementCredential{}, fmt.Errorf("decrypt management credential of %s: %w", providerID, err)
	}
	out := gateway.ManagementCredential{
		BaseURL:    base,
		Credential: modelgateway.Credential{Value: string(key), BoundDestination: row.BoundDestination},
		ScopeRef:   row.ExternalScopeRef,
	}
	clear(key)
	return out, nil
}

func toRouteAccountQuota(snap *domain.SubscriptionQuotaSnapshot) (route.AccountQuota, bool) {
	if snap == nil {
		return route.AccountQuota{}, false
	}
	var chosen *domain.SubscriptionQuotaWindow
	for i := range snap.Windows {
		w := &snap.Windows[i]
		if w.Aside || w.Unlimited {
			continue
		}
		if chosen == nil {
			chosen = w
			continue
		}
		if w.UsedPercent >= 100 && chosen.UsedPercent < 100 {
			chosen = w
		} else if w.WindowSeconds >= 86400 && chosen.WindowSeconds < 86400 && chosen.UsedPercent < 100 {
			chosen = w
		} else if w.UsedPercent > chosen.UsedPercent && (w.WindowSeconds >= 86400) == (chosen.WindowSeconds >= 86400) {
			chosen = w
		}
	}
	if chosen == nil {
		return route.AccountQuota{Known: true, HasCredits: snap.HasCredits, IsSubscription: true, FreeQuota: true}, true
	}
	var resetsAt time.Time
	if chosen.ResetsAt != "" {
		resetsAt, _ = time.Parse(time.RFC3339, chosen.ResetsAt)
	}
	return route.AccountQuota{
		Known:          true,
		UsedPercent:    chosen.UsedPercent,
		ResetsAt:       resetsAt,
		WindowSpan:     time.Duration(chosen.WindowSeconds) * time.Second,
		HasCredits:     snap.HasCredits || chosen.HasCredits,
		IsSubscription: true,
		FreeQuota:      true,
	}, true
}

func (s *CredentialService) RefreshChatGPTAccountToken(
	ctx context.Context,
	tenantID, providerID, accountID, staleAccessToken, reason string,
	refreshFn func(ctx context.Context, prev chatgpt.Credentials, reason string) (chatgpt.Credentials, bool, error),
) (modelgateway.Credential, gateway.AccountRouteMeta, bool, error) {
	if tenantID == "" || accountID == "" || refreshFn == nil {
		return modelgateway.Credential{}, gateway.AccountRouteMeta{}, false, errors.New("missing refresh parameters")
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
	defer cancel()

	var (
		outCred    modelgateway.Credential
		outMeta    gateway.AccountRouteMeta
		gone       bool
		revokedErr error
		changed    bool
	)
	err := s.store.WithScopeTx(rctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockSubscriptionAccountRefresh(rctx, sqlc.LockSubscriptionAccountRefreshParams{
			TenantID: tenantID, AccountID: accountID,
		}); err != nil {
			return err
		}
		row, err := q.GetSubscriptionAccountForUpdate(rctx, sqlc.GetSubscriptionAccountForUpdateParams{
			TenantID: tenantID, ID: accountID,
		})
		if err != nil {
			return err
		}
		if row.Status != domain.AccountStatusActive || !row.SecretID.Valid || row.UpstreamProvider != domain.UpstreamChatGPT {
			return gateway.ErrCredentialDenied
		}
		plain, err := openSecretValue(s.box, tenantID, row.SecretID.String, row.SecretValueEnc, row.SecretBoundDestination, row.SecretAadVersion)
		if err != nil {
			return err
		}
		curRaw := string(plain)
		clear(plain)
		cur, err := chatgpt.ParseCredentials(curRaw)
		if err != nil {
			return err
		}
		if (staleAccessToken != "" && cur.AccessToken != staleAccessToken) ||
			(staleAccessToken == "" && row.TokenExpiresAt.Valid && row.TokenExpiresAt.Time.After(time.Now().UTC().Add(5*time.Minute))) {
			outCred = modelgateway.Credential{Value: curRaw}
			outMeta = gateway.AccountRouteMeta{
				AuthKind:           row.AuthKind,
				ExternalAccountRef: row.ExternalAccountRef,
				TokenVersion:       row.TokenVersion,
				PlanType:           row.PlanType,
				TokenExpiresAt:     utcTimePtr(row.TokenExpiresAt),
			}
			return nil
		}

		fresh, permanentGone, rerr := refreshFn(rctx, cur, reason)
		if rerr != nil {
			if permanentGone {
				if _, merr := q.MarkSubscriptionAccountError(rctx, sqlc.MarkSubscriptionAccountErrorParams{
					TenantID: tenantID, ID: accountID, ErrorCode: "UPSTREAM_ACCOUNT_REVOKED",
				}); merr != nil {
					return merr
				}
				if s.audit != nil {
					if aerr := s.audit.Record(rctx, q, audit.Entry{
						TenantID:     tenantID,
						ActorType:    audit.ActorSystem,
						ActorID:      "model-gateway",
						Action:       "markModelGatewayAccountError",
						ResourceType: "model_gateway_account",
						ResourceID:   accountID,
						Params:       map[string]any{"provider_id": providerID, "error_code": "UPSTREAM_ACCOUNT_REVOKED"},
					}); aerr != nil {
						return aerr
					}
				}
				if err := notifyModelGatewayConfigChangedTx(rctx, tx, tenantID); err != nil {
					return err
				}
				changed = true
				gone = true
				revokedErr = rerr
				return nil
			}
			return rerr
		}
		freshBytes, merr := fresh.MarshalSecretJSON()
		if merr != nil {
			return merr
		}
		defer clear(freshBytes)
		subBoundDest := row.SecretBoundDestination
		if subBoundDest == "" {
			subBoundDest = "subscription:" + row.UpstreamProvider
		}
		sealed, aadVer, serr := sealSecretForDestination(s.box, tenantID, row.SecretID.String, string(freshBytes), subBoundDest)
		if serr != nil {
			return serr
		}
		l4 := subscriptionCredentialLast4(domain.UpstreamChatGPT, string(freshBytes))
		if _, uerr := q.UpdateSecret(rctx, sqlc.UpdateSecretParams{
			TenantID:         tenantID,
			ID:               row.SecretID.String,
			ValueEnc:         sealed,
			Last4:            pgtype.Text{String: l4, Valid: l4 != ""},
			BoundDestination: text(subBoundDest),
			AadVersion:       pgtype.Int2{Int16: aadVer, Valid: true},
		}); uerr != nil {
			return uerr
		}
		var tokenExp pgtype.Timestamptz
		if fresh.ExpiresAt != nil && !fresh.ExpiresAt.IsZero() {
			tokenExp = ts(fresh.ExpiresAt.UTC())
		}
		updated, uerr := q.UpdateSubscriptionAccountTokenMeta(rctx, sqlc.UpdateSubscriptionAccountTokenMetaParams{
			TenantID:           tenantID,
			ID:                 accountID,
			PlanType:           fresh.PlanType,
			ExternalAccountRef: fresh.AccountID,
			TokenExpiresAt:     tokenExp,
		})
		if uerr != nil {
			return uerr
		}
		if s.audit != nil {
			if aerr := s.audit.Record(rctx, q, audit.Entry{
				TenantID:     tenantID,
				ActorType:    audit.ActorSystem,
				ActorID:      "model-gateway",
				Action:       "refreshModelAccountCredential",
				ResourceType: "model_gateway_account",
				ResourceID:   accountID,
				Params:       map[string]any{"provider_id": providerID, "last4": l4, "reason": reason},
			}); aerr != nil {
				return aerr
			}
		}
		if err := notifyModelGatewayConfigChangedTx(rctx, tx, tenantID); err != nil {
			return err
		}
		changed = true
		outCred = modelgateway.Credential{Value: string(freshBytes)}
		outMeta = gateway.AccountRouteMeta{
			AuthKind:           updated.AuthKind,
			ExternalAccountRef: updated.ExternalAccountRef,
			TokenVersion:       updated.TokenVersion,
			PlanType:           updated.PlanType,
			TokenExpiresAt:     utcTimePtr(updated.TokenExpiresAt),
		}
		return nil
	})
	if err == nil && changed {
		s.invalidateLocalTenant(tenantID)
	}
	if err == nil && revokedErr != nil {
		err = revokedErr
	}
	return outCred, outMeta, gone, err
}

func (s *CredentialService) MarkSubscriptionAccountRevoked(ctx context.Context, tenantID, providerID, accountID, errorCode string) error {
	if tenantID == "" || accountID == "" {
		return nil
	}
	if errorCode == "" {
		errorCode = "UPSTREAM_ACCOUNT_REVOKED"
	}
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.MarkSubscriptionAccountError(ctx, sqlc.MarkSubscriptionAccountErrorParams{
			TenantID: tenantID, ID: accountID, ErrorCode: errorCode,
		}); err != nil {
			return err
		}
		if s.audit != nil {
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				ActorType:    audit.ActorSystem,
				ActorID:      "model-gateway",
				Action:       "markModelGatewayAccountError",
				ResourceType: "model_gateway_account",
				ResourceID:   accountID,
				Params:       map[string]any{"provider_id": providerID, "error_code": errorCode},
			}); err != nil {
				return err
			}
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
	})
	if err == nil {
		s.invalidateLocalTenant(tenantID)
	}
	return err
}

const subscriptionQuotaObservedAtRefreshInterval = 30 * time.Second

func cloneSubscriptionQuotaSnapshot(in *domain.SubscriptionQuotaSnapshot) *domain.SubscriptionQuotaSnapshot {
	if in == nil {
		return nil
	}
	out := &domain.SubscriptionQuotaSnapshot{
		PlanType:   in.PlanType,
		HasCredits: in.HasCredits,
		ObservedAt: in.ObservedAt,
	}
	if in.Windows != nil {
		out.Windows = make([]domain.SubscriptionQuotaWindow, len(in.Windows))
		for i, w := range in.Windows {
			w.Remaining = clonePtr(w.Remaining)
			w.Entitlement = clonePtr(w.Entitlement)
			out.Windows[i] = w
		}
	}
	return out
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func subscriptionQuotaSnapshotsEqual(a, b *domain.SubscriptionQuotaSnapshot) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.PlanType != b.PlanType || a.HasCredits != b.HasCredits || len(a.Windows) != len(b.Windows) {
		return false
	}
	for i := range a.Windows {
		wa, wb := a.Windows[i], b.Windows[i]
		if wa.Name != wb.Name ||
			wa.UsedPercent != wb.UsedPercent ||
			wa.WindowSeconds != wb.WindowSeconds ||
			wa.ResetsAt != wb.ResetsAt ||
			wa.Unlimited != wb.Unlimited ||
			wa.HasCredits != wb.HasCredits ||
			wa.Aside != wb.Aside ||
			!equalInt64Ptr(wa.Remaining, wb.Remaining) ||
			!equalInt64Ptr(wa.Entitlement, wb.Entitlement) {
			return false
		}
	}
	return true
}

func (s *CredentialService) MergeSubscriptionObservedQuota(
	ctx context.Context,
	tenantID, _ string,
	accountID string,
	windows []domain.SubscriptionQuotaWindow,
	creditsActive *bool,
	observedAt time.Time,
) error {
	if tenantID == "" || accountID == "" || len(windows) == 0 {
		return nil
	}
	obsUTC := observedAt.UTC()
	routingChanged := false
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		row, err := q.GetSubscriptionAccountQuotaForUpdate(ctx, sqlc.GetSubscriptionAccountQuotaForUpdateParams{
			TenantID: tenantID, ID: accountID,
		})
		if err != nil {
			return err
		}
		prev := domain.ParseSubscriptionQuotaSnapshot(row.QuotaSnapshot)
		var snap *domain.SubscriptionQuotaSnapshot
		if prev == nil {
			snap = &domain.SubscriptionQuotaSnapshot{PlanType: row.PlanType}
		} else {
			snap = cloneSubscriptionQuotaSnapshot(prev)
		}
		if creditsActive != nil {
			snap.HasCredits = *creditsActive
		}
		for _, obs := range windows {
			matched := false
			for i := range snap.Windows {
				if snap.Windows[i].WindowSeconds > 0 && snap.Windows[i].WindowSeconds == obs.WindowSeconds {
					snap.Windows[i].UsedPercent = obs.UsedPercent
					if obs.ResetsAt != "" {
						snap.Windows[i].ResetsAt = obs.ResetsAt
					}
					if creditsActive != nil {
						snap.Windows[i].HasCredits = *creditsActive
					}
					matched = true
					break
				}
			}
			if !matched {
				if creditsActive != nil {
					obs.HasCredits = *creditsActive
				}
				snap.Windows = append(snap.Windows, obs)
			}
		}
		semanticallyUnchanged := prev != nil &&
			subscriptionQuotaSnapshotsEqual(prev, snap) &&
			(snap.PlanType == "" || snap.PlanType == row.PlanType)
		if semanticallyUnchanged &&
			row.ObservedAt.Valid &&
			obsUTC.Sub(row.ObservedAt.Time.UTC()) < subscriptionQuotaObservedAtRefreshInterval {
			return nil
		}
		snap.ObservedAt = obsUTC.Format(time.RFC3339)
		raw, err := json.Marshal(snap)
		if err != nil {
			return err
		}
		if err = q.UpdateSubscriptionAccountQuotaExec(ctx, sqlc.UpdateSubscriptionAccountQuotaExecParams{
			TenantID:      tenantID,
			ID:            accountID,
			QuotaSnapshot: raw,
			ObservedAt:    ts(obsUTC),
			PlanType:      snap.PlanType,
		}); err != nil {
			return err
		}
		if semanticallyUnchanged {
			return nil
		}
		if err := notifyModelGatewayConfigChangedTx(ctx, tx, tenantID); err != nil {
			return err
		}
		routingChanged = true
		return nil
	})
	if err == nil && routingChanged {
		s.invalidateLocalTenant(tenantID)
	}
	return err
}
