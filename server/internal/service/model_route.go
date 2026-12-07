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

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var (
	_ gateway.ModelRouteResolver  = (*CredentialService)(nil)
	_ gateway.RouteRevisionFencer = (*CredentialService)(nil)
)

// WithPublishedRevisionFence 在 Gateway 施加冷却重置的瞬间对目标路由组行加 FOR SHARE 锁并校验当前已发布版本仍等于 revisionID，
// 通过后在持锁事务窗口内执行纯内存回调 fn；若路由组不存在、未发布或已切换到新版本，返回 gateway.ErrRouteRevisionConflict（D-125）。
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

// ResolveModelRoute 实现 gateway.ModelRouteResolver（M6 L 阶段 1，plan §4.1 第 3–4 步）：在 caller 租户的作用域内按模型 slug
// 读取已发布路由组的当前发布版本（不可变快照）；路由组不允许 caller 的项目时与不存在相同（ErrModelRouteNotFound）。成员按
// 连接、目录条目与账户的当前状态过滤（每次请求查库，停用立即生效），并带上账户设置的调度限制；连接的插件对租户不可用（租户
// 停用或平台禁止）的成员记入 Skipped（带原因）。不返回任何凭据。
func (s *CredentialService) ResolveModelRoute(ctx context.Context, caller gateway.Upstream, model string) (gateway.ModelRoute, error) {
	var out gateway.ModelRoute
	if caller.TenantID == "" || caller.ProjectID == "" || model == "" {
		return out, gateway.ErrModelRouteNotFound
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: caller.TenantID}, func(q *sqlc.Queries) error {
		g, err := q.GetPublishedModelRoute(ctx, sqlc.GetPublishedModelRouteParams{TenantID: caller.TenantID, ModelSlug: model})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrModelRouteNotFound
		}
		if err != nil {
			return err
		}
		if !domain.ProjectAllowed(g.AllowedProjectIds, caller.ProjectID) {
			return gateway.ErrModelRouteNotFound
		}
		out, err = s.buildModelRoute(ctx, q, caller, g.RouteGroupID, model, g.RevisionID, g.StrategySnapshot, g.MembersSnapshot)
		return err
	})
	if err != nil && !errors.Is(err, gateway.ErrModelRouteNotFound) {
		return gateway.ModelRoute{}, fmt.Errorf("resolve model route: %w", err)
	}
	return out, err
}

// buildModelRoute 把发布版本的快照解析为路由：成员按连接、目录条目与账户的当前状态过滤（每次请求查库，停用立即生效），带上账户的调度
// 限制、价格快照与成员在快照中的序号；插件对租户不可用的成员记入 Skipped。调用方已在租户作用域内并校验过路由组。
func (s *CredentialService) buildModelRoute(ctx context.Context, q *sqlc.Queries, caller gateway.Upstream, groupID, modelSlug, revisionID string,
	strategyRaw, membersRaw []byte,
) (gateway.ModelRoute, error) {
	var strategy domain.RouteStrategySnapshot
	var members []domain.RouteMember
	if err := json.Unmarshal(strategyRaw, &strategy); err != nil {
		return gateway.ModelRoute{}, fmt.Errorf("decode strategy of revision %s: %w", revisionID, err)
	}
	if err := json.Unmarshal(membersRaw, &members); err != nil {
		return gateway.ModelRoute{}, fmt.Errorf("decode members of revision %s: %w", revisionID, err)
	}
	out := gateway.ModelRoute{
		RouteGroupID: groupID, ModelSlug: modelSlug, RevisionID: revisionID, Strategy: strategy.Strategy,
		AffinityMode: strategy.EffectiveAffinity(), SinkMode: strategy.EffectiveSink(),
		FirstTokenTimeoutSec: strategy.FirstTokenTimeoutSec, PatienceSec: strategy.PatienceSec,
		BaseURLs:      map[string]*url.URL{},
		ProviderURLs:  map[string]map[wire.Protocol]gateway.ResolvedUpstreamURL{},
		AccountLimits: map[string]domain.AccountLimits{},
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
	if len(providerIDs) == 0 {
		return out, nil
	}
	tid, pids := caller.TenantID, providerIDs
	providers, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: tid, ProviderIds: pids})
	if err != nil {
		return out, err
	}
	entries, err := q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: tid, ProviderIds: pids})
	if err != nil {
		return out, err
	}
	accounts, err := q.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: tid, ProviderIds: pids})
	if err != nil {
		return out, err
	}
	plugins, err := gatewayPluginStates(ctx, q, tid, s.failedPlugins)
	if err != nil {
		return out, err
	}
	// 推理强度的取舍方向（D-084 第 155 项）：连接覆盖优先，否则取平台设置；每次请求读取，修改立即生效
	settings, err := modelGatewaySettings(ctx, q)
	if err != nil {
		return out, err
	}
	// 租户安全策略（D-122 loop_guard / stream_continuation / pii_masking / content_routing）：每次请求读取，修改立即生效
	policy, err := loadSecurityPolicy(ctx, q, tid)
	if err != nil {
		return out, err
	}
	out.LoopGuard = policy.ModelGatewayLoopGuard
	out.StreamContinuation = policy.ModelGatewayStreamContinuation
	out.PIIMasking = policy.ModelGatewayPIIMasking
	out.ContentRoutingEnabled = policy.ModelGatewayContentRouting
	out.ContentRouting = strategy.ContentRouting
	// 租户级声明式策略规则（D-127）：同事务读取，新增、修改、停用与删除对下一次请求立即生效。
	policyRows, err := q.ListEnabledModelGatewayPolicies(ctx, tid)
	if err != nil {
		return out, err
	}
	if out.Policies, err = decodeModelGatewayPolicies(policyRows); err != nil {
		return out, err
	}
	usable := map[string]sqlc.ListModelRouteProvidersRow{}
	skipped := map[string]gateway.SkippedMember{}
	for _, p := range providers {
		if p.Status != domain.GatewayStatusActive || !domain.ProjectAllowed(p.AllowedProjectIds, caller.ProjectID) {
			continue
		}
		// the plugin is disabled for the tenant or denied by the platform: no new requests through its connections
		if reason := gatewayPluginReason(plugins, p.PluginKey); reason != "" {
			skipped[p.ID] = gateway.SkippedMember{ProviderID: p.ID, PluginKey: p.PluginKey, Reason: reason}
			continue
		}
		usable[p.ID] = p
		byProto := map[wire.Protocol]gateway.ResolvedUpstreamURL{}
		for _, wp := range []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic} {
			if u, ok := gatewayProtocolURL(p, string(wp)); ok {
				byProto[wp] = u
			}
		}
		if len(byProto) > 0 {
			out.ProviderURLs[p.ID] = byProto
		}
		// 仅在未配置独立按协议地址（外部连接或旧版单地址供应商）时填充通用 BaseURLs，避免协议表缺失时回退到其他协议的端点。
		hasPerProto := p.ProviderKind == domain.GatewayKindNative &&
			(strings.TrimSpace(p.ChatBaseUrl) != "" || strings.TrimSpace(p.ResponsesBaseUrl) != "" || strings.TrimSpace(p.AnthropicBaseUrl) != "")
		if !hasPerProto {
			if base, ok := gatewayBaseURL(p); ok {
				out.BaseURLs[p.ID] = base
			}
		}
	}
	byProvider := map[string][]string{}
	for _, a := range accounts {
		byProvider[a.ProviderID] = append(byProvider[a.ProviderID], a.ID)
		if a.MaxConcurrency.Valid || a.MaxRpm.Valid {
			out.AccountLimits[a.ID] = domain.AccountLimits{MaxConcurrency: int4Ptr(a.MaxConcurrency), MaxRPM: int4Ptr(a.MaxRpm)}
		}
	}
	for i, m := range members {
		if skip, ok := skipped[m.ProviderID]; ok {
			out.Skipped = append(out.Skipped, skip)
			continue
		}
		p, ok := usable[m.ProviderID]
		entry, served := catalogServes(entries, m)
		if !ok || !served {
			continue
		}
		priceSnap := entryPrice(entry)
		pricePerM, cacheReadPerM, hasPrice := blendedPricePerMillion(priceSnap)
		var ctxTokens int64
		if entry.ContextTokens.Valid && entry.ContextTokens.Int32 > 0 {
			ctxTokens = int64(entry.ContextTokens.Int32)
		}
		member := route.Member{
			SnapshotIndex: i, HasSnapshotIndex: true,
			ProviderID: m.ProviderID, PluginKey: p.PluginKey, Conversion: p.Conversion, Protocol: wire.Protocol(m.Protocol), BackendModel: m.BackendModel,
			Priority: m.Priority, Weight: m.Weight, Accounts: byProvider[m.ProviderID],
			EffortRoundDown: domain.EffectiveEffortRounding(settings.EffortRounding, p.EffortRounding) == domain.EffortRoundDown,
			ContextTokens:   ctxTokens, PricePerMillion: pricePerM, CacheReadPricePerMillion: cacheReadPerM, HasPrice: hasPrice,
			ReasoningEffort: m.ReasoningEffort,
		}
		if p.ProviderKind == domain.GatewayKindExternal {
			// an external connection's inference credential is on the connection; its accounts are the backend's
			member.Accounts, member.ConnectionCredential = nil, true
			// item 195: the tenant admin attests the backend serves the connection's models from one upstream account
			member.SingleUpstreamAccount = p.SingleUpstreamAccount && domain.SingleUpstreamAccountPlugin(p.PluginKey)
		}
		out.Members = append(out.Members, member)
		out.MemberIndexes = append(out.MemberIndexes, i)
		out.Prices = append(out.Prices, priceSnap)
	}
	// Resolve optional native-only decision model target (D-122 §1 & §3④: must be tenant-owned,
	// project-authorized, active native provider with an enabled catalog entry and active account).
	if out.ContentRoutingEnabled && strategy.ContentRouting != nil && strategy.ContentRouting.DecisionModel != nil {
		dm := strategy.ContentRouting.DecisionModel
		if p, ok := usable[dm.ProviderID]; ok && p.ProviderKind == domain.GatewayKindNative && p.PluginKey == domain.GatewayPluginOpenGent {
			dmURL, hasDMURL := gatewayProtocolURL(p, dm.Protocol)
			if entry, served := catalogServes(entries, domain.RouteMember{
				ProviderID: dm.ProviderID, BackendModel: dm.BackendModel, Protocol: dm.Protocol,
			}); served && len(byProvider[dm.ProviderID]) > 0 && hasDMURL {
				out.DecisionTarget = &gateway.DecisionTarget{
					ProviderID:   dm.ProviderID,
					BaseURL:      dmURL.URL,
					PathStyle:    dmURL.PathStyle,
					AuthHeader:   dmURL.AuthHeader,
					Protocol:     wire.Protocol(dm.Protocol),
					BackendModel: dm.BackendModel,
					Accounts:     byProvider[dm.ProviderID],
					TimeoutMS:    dm.TimeoutMS,
					Hints:        dm.Hints,
					Price:        entryPrice(entry),
				}
			}
		}
	}
	return out, nil
}

// catalogServes finds the enabled catalog entry of the member's connection that publishes its backend
// model on its protocol.
func catalogServes(entries []sqlc.ListModelRouteCatalogEntriesRow, m domain.RouteMember) (sqlc.ListModelRouteCatalogEntriesRow, bool) {
	for _, e := range entries {
		if e.ProviderID == m.ProviderID && e.BackendModel == m.BackendModel && e.BackendRouteRef == m.BackendRouteRef &&
			slices.Contains(e.Protocols, m.Protocol) {
			return e, true
		}
	}
	return sqlc.ListModelRouteCatalogEntriesRow{}, false
}

// entryPrice is the catalog entry's price as of this request, nil when it has none (or a stored price no
// longer passes validation: the request is then unpriced rather than mispriced).
func entryPrice(e sqlc.ListModelRouteCatalogEntriesRow) *gateway.ModelPriceSnapshot {
	price, ok := decodePrice(e.PriceSnapshot)
	if !ok {
		return nil
	}
	return &gateway.ModelPriceSnapshot{CatalogEntryID: e.ID, Price: price}
}

// decodePrice reads a catalog entry's price_snapshot column.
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

// blendedPricePerMillion returns comparable per-million-token prices (input+output and cache read)
// for cheapest / free_first / free_cheapest routing (matching Magpie's Seat.Cost & Seat.CacheCost).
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

// gatewayProtocolURL resolves a connection's inference URL, path join style and auth header for a
// specific wire protocol (D-124).
func gatewayProtocolURL(p sqlc.ListModelRouteProvidersRow, proto string) (gateway.ResolvedUpstreamURL, bool) {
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
	resolved, ok := domain.ResolveNativeProviderURL(
		p.UpstreamProvider, p.UpstreamBaseUrl, p.ChatBaseUrl, p.ResponsesBaseUrl, p.AnthropicBaseUrl, proto,
	)
	if !ok {
		return gateway.ResolvedUpstreamURL{}, false
	}
	u, err := url.Parse(resolved.Raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return gateway.ResolvedUpstreamURL{}, false
	}
	return gateway.ResolvedUpstreamURL{URL: u, PathStyle: resolved.PathStyle, AuthHeader: p.AuthHeader}, true
}

// gatewayBaseURL is a connection's base for inference: a native connection's own upstream address, else its
// vendor's official one; an external connection's inference address (never its management address).
func gatewayBaseURL(p sqlc.ListModelRouteProvidersRow) (*url.URL, bool) {
	if p.ProviderKind == domain.GatewayKindExternal {
		u, err := url.Parse(p.InferenceBaseUrl)
		if p.InferenceBaseUrl == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, false
		}
		return u, true
	}
	for _, proto := range []string{string(probeProtocol(p)), domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolAnthropic} {
		if proto == "" {
			continue
		}
		if res, ok := gatewayProtocolURL(p, proto); ok {
			return res.URL, true
		}
	}
	return nil, false
}

// ModelCredential 实现 gateway.ModelRouteResolver：在租户作用域内读取账户的上游凭据密文（账户与连接启用、密钥用途为
// upstream_credential），以 Secret Box 按密钥的用途绑定解密。accountID 为空时是外部连接自身的推理凭据（连接启用、
// 密钥用途为 backend_inference；管理凭据从不用于推理）。明文只返回给本次尝试，不缓存、不记录。
func (s *CredentialService) ModelCredential(ctx context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error) {
	return s.ModelCredentialAtVersion(ctx, tenantID, providerID, accountID, time.Time{})
}

var _ gateway.ModelAtomicProbeResolver = (*CredentialService)(nil)

// ModelCredentialAtVersion 在单条 SQL 查询中同时读取凭据密文与供应商 updated_at；
// 当 expectedUpdatedAt 非零且供应商行已发生并发更新时拒绝解密并返回 ErrCredentialDenied，防止把新密钥发往旧地址（D-124）。
func (s *CredentialService) ModelCredentialAtVersion(ctx context.Context, tenantID, providerID, accountID string, expectedUpdatedAt time.Time) (modelgateway.Credential, error) {
	var row sqlc.GetModelGatewayAccountCredentialRow
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if accountID == "" {
			c, err := q.GetModelGatewayConnectionCredential(ctx, sqlc.GetModelGatewayConnectionCredentialParams{
				TenantID: tenantID, ProviderID: providerID,
			})
			row = sqlc.GetModelGatewayAccountCredentialRow(c)
			return err
		}
		var err error
		row, err = q.GetModelGatewayAccountCredential(ctx, sqlc.GetModelGatewayAccountCredentialParams{
			TenantID: tenantID, ProviderID: providerID, AccountID: accountID,
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return modelgateway.Credential{}, gateway.ErrCredentialDenied
	}
	if err != nil {
		return modelgateway.Credential{}, fmt.Errorf("load credential of %s/%s: %w", providerID, accountID, err)
	}
	if !expectedUpdatedAt.IsZero() && (!row.UpdatedAt.Valid || !row.UpdatedAt.Time.Equal(expectedUpdatedAt)) {
		return modelgateway.Credential{}, gateway.ErrCredentialDenied
	}
	key, err := s.box.Open(row.ValueEnc, secretPurpose(tenantID, row.SecretID))
	if err != nil {
		return modelgateway.Credential{}, fmt.Errorf("decrypt credential of %s/%s: %w", providerID, accountID, err)
	}
	cred := modelgateway.Credential{Value: string(key)}
	clear(key)
	return cred, nil
}

var _ gateway.ModelConnectionResolver = (*CredentialService)(nil)

// ModelConnectionProbe 实现 gateway.ModelConnectionResolver（连接测试 `:test`）：在租户作用域内读取连接的当前配置，与 `/m/` 使用
// 同一组查询（ListModelRouteProviders / ListModelRouteAccounts）与同一个推理地址规则；自有供应商取第一个启用且有凭据的账户。
// 插件对租户不可用时与连接停用相同（Active 为 false）。
// 不返回凭据（由 Gateway 随后经 ModelCredential 解密）。
func (s *CredentialService) ModelConnectionProbe(ctx context.Context, tenantID, providerID string) (gateway.ModelConnectionProbe, error) {
	var out gateway.ModelConnectionProbe
	if tenantID == "" || providerID == "" {
		return out, gateway.ErrModelConnectionNotFound
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: tenantID, ProviderIds: []string{providerID}})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return gateway.ErrModelConnectionNotFound
		}
		p := rows[0]
		plugins, err := gatewayPluginStates(ctx, q, tenantID, s.failedPlugins)
		if err != nil {
			return err
		}
		proto := probeProtocol(p)
		out = gateway.ModelConnectionProbe{
			PluginKey: p.PluginKey, External: p.ProviderKind == domain.GatewayKindExternal,
			// a connection whose plugin is disabled for the tenant is not tested (as a disabled connection)
			Active:              p.Status == domain.GatewayStatusActive && gatewayPluginReason(plugins, p.PluginKey) == "",
			ProviderUpdatedAt:   p.UpdatedAt.Time,
			Protocol:            proto,
			AuthHeader:          p.AuthHeader,
			ModelsURL:           p.ModelsUrl,
			BaseAPI:             p.BaseApi,
			UpstreamProvider:    p.UpstreamProvider,
			ChatBaseURL:         p.ChatBaseUrl,
			ResponsesBaseURL:    p.ResponsesBaseUrl,
			AnthropicBaseURL:    p.AnthropicBaseUrl,
			FetchModelsDisabled: !p.FetchModels,
			// the management tier the connection has (a confirmed scope) and the one it asks for (for the scope probe)
			ManagementScope: domain.ManagementScopeState{
				Scope: p.ManagementScope, Result: p.ManagementResult, DedicatedAllowed: p.DedicatedAllowed, Attested: p.DedicatedAttested,
			}.Effective(),
		}
		if p.ManagementScope != domain.GatewayManagementScopeNone {
			out.RequestedManagementScope = p.ManagementScope
		}
		hasPerProto := p.ProviderKind == domain.GatewayKindNative &&
			(strings.TrimSpace(p.ChatBaseUrl) != "" || strings.TrimSpace(p.ResponsesBaseUrl) != "" || strings.TrimSpace(p.AnthropicBaseUrl) != "")
		if res, ok := gatewayProtocolURL(p, string(proto)); ok {
			out.BaseURL, out.PathStyle = res.URL, res.PathStyle
		} else if !hasPerProto {
			if base, ok := gatewayBaseURL(p); ok {
				out.BaseURL = base
			}
		}
		if out.External {
			return nil
		}
		accounts, err := q.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: tenantID, ProviderIds: []string{providerID}})
		if err != nil {
			return err
		}
		if len(accounts) > 0 {
			out.AccountID = accounts[0].ID
		}
		return nil
	})
	if err != nil && !errors.Is(err, gateway.ErrModelConnectionNotFound) {
		return gateway.ModelConnectionProbe{}, fmt.Errorf("load model gateway connection %s: %w", providerID, err)
	}
	return out, err
}

// probeProtocol is the protocol a connection test probes with: respects base_api and explicit
// per-protocol URLs on native connections, falling back to upstream_provider; external connections
// leave it to the connector.
func probeProtocol(p sqlc.ListModelRouteProvidersRow) wire.Protocol {
	if p.ProviderKind == domain.GatewayKindExternal {
		return ""
	}
	return wire.Protocol(domain.DefaultCatalogProtocol(p.BaseApi, p.UpstreamProvider, p.ChatBaseUrl, p.ResponsesBaseUrl, p.AnthropicBaseUrl))
}

var _ gateway.ModelManagementResolver = (*CredentialService)(nil)

// ModelManagementCredential 实现 gateway.ModelManagementResolver（plan §6.1.1）：在租户作用域内读取外部连接的管理地址与管理凭据
// 密文（连接启用、密钥用途为 backend_management），以 Secret Box 按密钥的用途绑定解密。只有 Gateway 的管理端点调用它；`/m/` 的
// ModelRouteResolver 不包含此方法，ModelCredential 也只解密推理（backend_inference）与账户（upstream_credential）用途的密钥，
// 推理路径拿不到管理凭据。管理地址按推理地址的规则校验（http / https 且有主机）。明文只返回给本次调用，不缓存、不记录。
func (s *CredentialService) ModelManagementCredential(ctx context.Context, tenantID, providerID string) (gateway.ManagementCredential, error) {
	return s.managementCredential(ctx, tenantID, providerID, func(q *sqlc.Queries) (sqlc.GetModelGatewayManagementCredentialRow, error) {
		return q.GetModelGatewayManagementCredential(ctx, sqlc.GetModelGatewayManagementCredentialParams{TenantID: tenantID, ProviderID: providerID})
	})
}

var _ gateway.ModelCleanupResolver = (*CredentialService)(nil)

// ModelCleanupCredential 实现 gateway.ModelCleanupResolver：同 ModelManagementCredential，但连接可以是停用的——只供 tokens.cleanup 使用，
// 控制面在删除连接的托管 Key 之前先停用连接（第 331 项）。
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
	key, err := s.box.Open(row.ValueEnc, secretPurpose(tenantID, row.SecretID))
	if err != nil {
		return gateway.ManagementCredential{}, fmt.Errorf("decrypt management credential of %s: %w", providerID, err)
	}
	out := gateway.ManagementCredential{BaseURL: base, Credential: modelgateway.Credential{Value: string(key)}, ScopeRef: row.ExternalScopeRef}
	clear(key)
	return out, nil
}
