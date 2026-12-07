package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// instanceGatewayProtocols 是实例内 Agent 使用的客户端协议（M6 L）：Claude Code 用 Anthropic Messages，Codex 用 OpenAI
// Responses（config.toml 的 wire_api），Qwen Code 等 OpenAI 兼容的 ACP Agent 用 OpenAI Chat。
var instanceGatewayProtocols = []string{adapter.GatewayAnthropic, adapter.GatewayResponses, adapter.GatewayChat}

// instanceBuiltinGatewayProtocols 是随 Runtime 提供的内置 Agent（Claude Code、Codex）的协议；ACP Agent（chat）只在租户启用
// 并进入 ACPDelivery 时判断与告警。
var instanceBuiltinGatewayProtocols = []string{adapter.GatewayAnthropic, adapter.GatewayResponses}

// builtinGatewayAgents 是内置协议对应的 Agent key（instance.warning 的 agent 字段）。
var builtinGatewayAgents = map[string]string{adapter.GatewayAnthropic: "claude-code", adapter.GatewayResponses: "codex"}

// no_model_route 警告的 reason：没有可用的已发布路由组，或部署 / Runtime 不能经模型网关（此时所有协议都没有模型）。
const (
	noModelRouteNoRouteGroup       = "no_route_group"
	noModelRouteGatewayUnavailable = "gateway_unavailable"
)

// noModelRouteWarning 组装 no_model_route 警告的 data（只有协议、Agent 与固定文案，不含 Key 与路由组 ID）。
func noModelRouteWarning(agent, protocol, reason string) map[string]any {
	return map[string]any{
		"code": lifecycle.WarningNoModelRoute, "agent": agent, "protocol": protocol, "reason": reason,
		"message": lifecycle.NoModelRouteMessage,
	}
}

// missingBuiltinWarnings 返回网关专用模式下内置 Agent 中没有模型的协议对应的警告（source 为 gateway 或 none）。
func (r instanceGatewayRoutes) missingBuiltinWarnings(source domain.InstanceModelSource) []map[string]any {
	reason := noModelRouteNoRouteGroup
	if source != domain.ModelSourceGateway {
		reason = noModelRouteGatewayUnavailable
	}
	var out []map[string]any
	for _, p := range instanceBuiltinGatewayProtocols {
		if len(r.Models[p]) == 0 {
			out = append(out, noModelRouteWarning(builtinGatewayAgents[p], p, reason))
		}
	}
	return out
}

// EnvModelGateway 是网关专用模式下注入 T3 的模型网关状态（M6 L）：有网关条目时为 "1"（就绪），没有可用路由组或部署 /
// Runtime 不能经模型网关时为 EnvModelGatewayPending。T3 平台模式据此在环境描述符中报告 opengent.modelGatewayStatus
// （ready / pending；没有该变量时为 off），客户端显示"模型由组织管理"与暂无可用模型的提示。模型供应商模式不注入。
const EnvModelGateway = "T3CODE_OPENGENT_MODEL_GATEWAY"

// EnvModelGatewayPending 是网关专用模式下没有任何网关条目时 EnvModelGateway 的值（旧版 T3 视为未开启）。
const EnvModelGatewayPending = "pending"

// instanceGatewayRoutes 是实例可用的已发布路由组，按客户端协议分组。
type instanceGatewayRoutes struct {
	// Models 是协议 → 可用路由组的模型（slug 为路由组的模型名，按模型名排序）。
	Models map[string][]adapter.Model
	// RouteGroupIDs 是至少一个协议可用的路由组（写入审计）。
	RouteGroupIDs []string
}

// entries 返回下发给 Runtime Agent 的模型网关条目：每个有可用路由组的协议一条，不带 ID 与 Key（实例证书 + 占位凭据，D-077）。
func (r instanceGatewayRoutes) entries() []adapter.ModelProvider {
	var out []adapter.ModelProvider
	for _, proto := range instanceGatewayProtocols {
		if models := r.Models[proto]; len(models) > 0 {
			out = append(out, adapter.ModelProvider{Gateway: proto, Type: adapter.GatewayType(proto), Models: models})
		}
	}
	return out
}

// applyEnv 按是否有模型网关条目设置 EnvModelGateway（只在网关专用模式下调用）。
func (r instanceGatewayRoutes) applyEnv(env map[string]string) {
	if len(r.entries()) > 0 {
		env[EnvModelGateway] = "1"
		return
	}
	env[EnvModelGateway] = EnvModelGatewayPending
}

// InstanceGatewayModels 返回运行中实例应有的模型网关条目（lifecycle.ModelSource，路由组变更的热更新）：只在实例的模型来源
// 是模型网关时（租户策略、部署开关与 Runtime 能力同 InstanceConfig）返回 ok，条目与启动配置相同。只读元数据，不读取或
// 解密任何凭据，也不写审计（启动配置已审计所用路由组；运行中推送不改变实例可调用的范围，Gateway 每次请求按库校验）。
// 租户策略 model_gateway_restart_changes 不是默认值时带 ApplyRemovals（第 239 项）。
func (s *ModelProviderService) InstanceGatewayModels(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (runtimeagent.ModelsRequest, bool, error) {
	out := runtimeagent.ModelsRequest{ModelProviders: []adapter.ModelProvider{}}
	ok := false
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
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
		routes, err := listInstanceGatewayRoutes(ctx, q, inst)
		if err != nil {
			return err
		}
		out.ModelProviders = append(out.ModelProviders, routes.entries()...)
		// 第 239 项：租户策略 model_gateway_restart_changes 不是默认值时，被移除协议的模型立即从运行中的列表去掉。
		out.ApplyRemovals = policy.ApplyModelRemovals()
		ok = true
		return nil
	})
	if err != nil {
		return out, false, fmt.Errorf("instance gateway models of %s: %w", inst.ID, err)
	}
	return out, ok, nil
}

// listInstanceGatewayRoutes 在实例租户的作用域内找出实例所在项目可用的已发布路由组（M6 L），见 listProjectGatewayRoutes。
func listInstanceGatewayRoutes(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (instanceGatewayRoutes, error) {
	return listProjectGatewayRoutes(ctx, q, inst.TenantID, inst.ProjectID)
}

// listProjectGatewayRoutes 找出项目可用的已发布路由组（M6 L；虚拟 Key 按 Key 的项目解析，规则相同），可用性与 Gateway 解析路由
// （CredentialService.ResolveModelRoute）一致：路由组允许该项目；当前发布版本中至少一个成员的连接启用、允许该项目、
// 有可用的上游地址与启用的账户，目录条目启用并支持成员协议；成员协议与客户端协议相同或可以转换（D-078）。
// 只读元数据，不读取任何凭据。
func listProjectGatewayRoutes(ctx context.Context, q *sqlc.Queries, tenantID, projectID string) (instanceGatewayRoutes, error) {
	out := instanceGatewayRoutes{Models: map[string][]adapter.Model{}}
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
	for _, g := range groups {
		if !domain.ProjectAllowed(g.AllowedProjectIds, projectID) {
			continue
		}
		var members []domain.RouteMember
		if err := json.Unmarshal(g.MembersSnapshot, &members); err != nil {
			return out, fmt.Errorf("decode members of route group %s: %w", g.RouteGroupID, err)
		}
		for _, m := range members {
			if !slices.Contains(providerIDs, m.ProviderID) {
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
		for _, proto := range instanceGatewayProtocols {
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
				_, servedByCatalog := catalogServes(entries, m)
				return servedByCatalog && (up == client || translate.Supported(client, up))
			}) {
				continue
			}
			out.Models[proto] = append(out.Models[proto], adapter.Model{Slug: g.row.ModelSlug, Name: g.row.Name})
			served = true
		}
		if served {
			out.RouteGroupIDs = append(out.RouteGroupIDs, g.row.RouteGroupID)
		}
	}
	return out, nil
}

// projectScopesOverlap 判定两个项目白名单（空切片表示全部项目）是否至少有一个共同允许的项目。
func projectScopesOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	return slices.ContainsFunc(a, func(id string) bool { return slices.Contains(b, id) })
}

// tenantAvailableModelProviderTypes 返回本租户当前可供 ACP Agent 使用的模型供应商类型（anthropic / openai）：
// 开启 instance_model_gateway（默认，D-123）时按租户已发布的可用路由组计算（anthropic 协议对应 anthropic，chat 协议
// 对应 openai）；关闭时沿用单连接模型供应商表。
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

// tenantGatewayProviderTypes 汇总租户已发布路由组在网关专用模式下可服务的 ACP 供应商类型（anthropic / openai）。
func tenantGatewayProviderTypes(ctx context.Context, q *sqlc.Queries, tenantID string) ([]string, error) {
	groups, err := q.ListInstanceModelRoutes(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	type group struct {
		row     sqlc.ListInstanceModelRoutesRow
		members []domain.RouteMember
	}
	var parsed []group
	var providerIDs []string
	for _, g := range groups {
		var members []domain.RouteMember
		if err := json.Unmarshal(g.MembersSnapshot, &members); err != nil {
			return nil, fmt.Errorf("decode members of route group %s: %w", g.RouteGroupID, err)
		}
		for _, m := range members {
			if !slices.Contains(providerIDs, m.ProviderID) {
				providerIDs = append(providerIDs, m.ProviderID)
			}
		}
		parsed = append(parsed, group{row: g, members: members})
	}
	if len(providerIDs) == 0 {
		return nil, nil
	}
	providers, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: tenantID, ProviderIds: providerIDs})
	if err != nil {
		return nil, err
	}
	entries, err := q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: tenantID, ProviderIds: providerIDs})
	if err != nil {
		return nil, err
	}
	accounts, err := q.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: tenantID, ProviderIds: providerIDs})
	if err != nil {
		return nil, err
	}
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
	var out []string
	add := func(t string) {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	acpProtocols := []struct {
		client       wire.Protocol
		providerType string
	}{
		{wire.Protocol(adapter.GatewayAnthropic), "anthropic"},
		{wire.Protocol(adapter.GatewayChat), "openai"},
	}
	for _, g := range parsed {
		for _, ap := range acpProtocols {
			if slices.Contains(out, ap.providerType) {
				continue
			}
			if slices.ContainsFunc(g.members, func(m domain.RouteMember) bool {
				p, ok := providerByID[m.ProviderID]
				if !ok || !projectScopesOverlap(g.row.AllowedProjectIds, p.AllowedProjectIds) {
					return false
				}
				if _, hasURL := gatewayProtocolURL(p, m.Protocol); !hasURL {
					return false
				}
				up := wire.Protocol(m.Protocol)
				_, servedByCatalog := catalogServes(entries, m)
				return servedByCatalog && (up == ap.client || translate.Supported(ap.client, up))
			}) {
				add(ap.providerType)
			}
		}
	}
	return out, nil
}

// managedModelTypes 返回实例所在项目由平台托管的供应商类型（anthropic / openai，M6 L）：有按项目可用的模型供应商且其下发方式
// 为凭据代换（代换方式，或直接注入方式但租户策略不允许、实例在平台资源池上），或租户策略开启实例经模型网关且有该类型 Agent
// 可用的已发布路由组；租户选择 model_gateway_unrouted_keys=block_all 时为全部类型。绑定 env 密钥时据此保护模型变量（domain.ValidBindingEnvName）；目标的用户隔离能力与 Runtime 版本在
// 绑定时未知，按能隔离、能代换估计，启动时 runtimeagent.Expand 再按实际下发的条目保护一次。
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
		// 只走模型网关且租户选择 block_all（待确认第 31 项）：没有路由组的协议同样视为托管。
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

// withholdModelEnv 在只走模型网关且租户选择 block_all 时（待确认第 31 项）去掉密钥上的模型变量名：这些变量一律视为托管，
// 已有的绑定（策略修改之前绑定的）不注入环境变量，密钥文件照常写入。在控制面完成，旧版 Runtime Agent 同样生效。
// 返回被去掉的变量名（写入审计）。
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
