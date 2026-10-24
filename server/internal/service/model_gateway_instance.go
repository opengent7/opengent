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

// EnvModelGateway 是实例的启动配置带模型网关条目时注入 T3 的开关（M6 L）：T3 平台模式据此在环境描述符中报告模型网关能力
// （t3code#42）；没有网关条目时不注入。
const EnvModelGateway = "T3CODE_OPENGENT_MODEL_GATEWAY"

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

// applyEnv 按是否有模型网关条目设置或删除 EnvModelGateway。
func (r instanceGatewayRoutes) applyEnv(env map[string]string) {
	if len(r.entries()) > 0 {
		env[EnvModelGateway] = "1"
		return
	}
	delete(env, EnvModelGateway)
}

// listInstanceGatewayRoutes 在实例租户的作用域内找出实例所在项目可用的已发布路由组（M6 L），可用性与 Gateway 解析路由
// （CredentialService.ResolveModelRoute）一致：路由组允许该项目；当前发布版本中至少一个成员的连接启用、允许该项目、
// 有可用的上游地址与启用的账户，目录条目启用并支持成员协议；成员协议与客户端协议相同或可以转换（D-078）。
// 只读元数据，不读取任何凭据。
func listInstanceGatewayRoutes(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (instanceGatewayRoutes, error) {
	out := instanceGatewayRoutes{Models: map[string][]adapter.Model{}}
	groups, err := q.ListInstanceModelRoutes(ctx, inst.TenantID)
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
		if !domain.ProjectAllowed(g.AllowedProjectIds, inst.ProjectID) {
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
	providers, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: inst.TenantID, ProviderIds: providerIDs})
	if err != nil {
		return out, err
	}
	entries, err := q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: inst.TenantID, ProviderIds: providerIDs})
	if err != nil {
		return out, err
	}
	accounts, err := q.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: inst.TenantID, ProviderIds: providerIDs})
	if err != nil {
		return out, err
	}
	withAccount := map[string]bool{}
	for _, a := range accounts {
		withAccount[a.ProviderID] = true
	}
	usable := map[string]bool{}
	for _, p := range providers {
		_, hasBase := gatewayBaseURL(p)
		usable[p.ID] = p.Status == domain.GatewayStatusActive && domain.ProjectAllowed(p.AllowedProjectIds, inst.ProjectID) &&
			hasBase && withAccount[p.ID]
	}
	for _, g := range allowed {
		served := false
		for _, proto := range instanceGatewayProtocols {
			client := wire.Protocol(proto)
			if !slices.ContainsFunc(g.members, func(m domain.RouteMember) bool {
				up := wire.Protocol(m.Protocol)
				_, servedByCatalog := catalogServes(entries, m)
				return usable[m.ProviderID] && servedByCatalog && (up == client || translate.Supported(client, up))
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
