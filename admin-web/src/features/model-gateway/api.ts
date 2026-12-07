import { collect, type components } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export type GatewayProvider = components["schemas"]["ModelGatewayProvider"];
export type GatewayPreset = components["schemas"]["ModelGatewayPreset"];
export type GatewayPresetRegion = components["schemas"]["ModelGatewayPresetRegion"];
export type GatewayAccount = components["schemas"]["ModelGatewayAccount"];
export type ConnectionTestResult = components["schemas"]["ModelGatewayConnectionTestResult"];
export type UpstreamModelList = components["schemas"]["ModelGatewayUpstreamModelList"];
export type UpstreamModel = components["schemas"]["ModelGatewayUpstreamModel"];
export type CatalogEntry = components["schemas"]["ModelCatalogEntry"];
export type ModelSync = components["schemas"]["ModelGatewayModelSync"];
export type SyncResult = components["schemas"]["ModelGatewaySyncResult"];
export type RouteGroup = components["schemas"]["ModelRouteGroup"];
export type RouteMember = components["schemas"]["ModelRouteMember"];
export type RouteMemberInput = components["schemas"]["ModelRouteMemberInput"];
export type RouteRevision = components["schemas"]["ModelRouteRevision"];
export type RouteGroupHealth = components["schemas"]["ModelRouteGroupHealth"];
export type RouteMemberHealth = components["schemas"]["ModelRouteMemberHealth"];
export type RouteAccountHealth = components["schemas"]["ModelRouteAccountHealth"];
export type RouteCooldown = components["schemas"]["ModelRouteCooldown"];
export type ResetRouteCooldownRequest =
  components["schemas"]["ResetModelRouteGroupCooldownRequest"];
export type ResetRouteCooldownResponse =
  components["schemas"]["ResetModelRouteGroupCooldownResponse"];
export type GatewayAccountLimits = components["schemas"]["ModelGatewayAccountLimits"];
export type RouteStrategy = components["schemas"]["ModelRouteStrategy"];
export type RouteAffinityMode = components["schemas"]["ModelRouteAffinityMode"];
export type RouteSinkMode = components["schemas"]["ModelRouteSinkMode"];
export type RouteContentRouting = components["schemas"]["ModelRouteContentRouting"];
export type RouteContentRule = components["schemas"]["ModelRouteContentRule"];
export type DetectProtocolsRequest = components["schemas"]["DetectModelGatewayProtocolsRequest"];
export type DetectProtocolsResponse = components["schemas"]["DetectModelGatewayProtocolsResponse"];
export type ProtocolProbeResult = components["schemas"]["ProtocolProbeResult"];
export type ModelProtocolProbeRow = components["schemas"]["ModelProtocolProbeRow"];
export type FetchUpstreamModelsRequest =
  components["schemas"]["FetchModelGatewayUpstreamModelsRequest"];
export type ProviderAuthHeader = NonNullable<GatewayProvider["auth_header"]>;
export type MemberReasoningEffort = NonNullable<RouteMember["reasoning_effort"]>;
export type PluginKey = GatewayProvider["plugin_key"];
export type TenantPlugin = components["schemas"]["ModelGatewayTenantPlugin"];
export type PlatformPlugin = components["schemas"]["ModelGatewayPlatformPlugin"];
export type PluginManifest = components["schemas"]["ModelGatewayPluginManifest"];
export type PluginCompatibility = components["schemas"]["ModelGatewayPluginCompatibility"];
export type PluginCapability = components["schemas"]["ModelGatewayPluginCapability"];
export type Protocol = CatalogEntry["protocols"][number];
export type ProviderCapabilities = components["schemas"]["ModelGatewayProviderCapabilities"];
export type ProviderCapability = components["schemas"]["ModelGatewayProviderCapability"];
export type ExternalQuota = components["schemas"]["ModelGatewayExternalQuota"];
export type ExternalUsage = components["schemas"]["ModelGatewayExternalUsage"];
export type ExternalPricing = components["schemas"]["ModelGatewayExternalPricing"];
export type ManagementErrorClass = components["schemas"]["ModelGatewayManagementErrorClass"];
export type BackendCost = components["schemas"]["ModelGatewayBackendCost"];
export type ExternalRoutes = components["schemas"]["ModelGatewayExternalRoutes"];
export type UsageRequest = components["schemas"]["ModelGatewayUsageRequest"];
export type ModelPricing = components["schemas"]["ModelGatewayModelPricing"];
export type ManagementScope = components["schemas"]["ModelGatewayManagementScope"];
export type ManagementProbeResult = components["schemas"]["ModelGatewayManagementProbeResult"];
export type ExternalAccounts = components["schemas"]["ModelGatewayExternalAccounts"];
export type BackendAccount = components["schemas"]["ModelGatewayBackendAccount"];
export type AccountQuota = components["schemas"]["ModelGatewayAccountQuota"];
export type Reconciliation = components["schemas"]["ModelGatewayReconciliation"];
export type ReconciliationReport = components["schemas"]["ModelGatewayReconciliationReport"];
export type ReconciliationDifference =
  components["schemas"]["ModelGatewayReconciliationDifference"];
export type ReconciliationFigures = components["schemas"]["ModelGatewayReconciliationFigures"];
export type ReconciliationDiffKind = ReconciliationDifference["kind"];
export type GatewayOperation = components["schemas"]["ModelGatewayOperation"];
export type GatewayOperationWarning = GatewayOperation["warnings"][number];
export type ProviderDeletion = components["schemas"]["ModelGatewayProviderDeletion"];
export type ReconcileScope = NonNullable<GatewayProvider["reconcile_scope"]>;
export type ReconcileNote = NonNullable<ReconciliationReport["notes"]>[number];
export type GatewayPolicy = components["schemas"]["ModelGatewayPolicy"];
export type GatewayPolicyMode = components["schemas"]["ModelGatewayPolicyMode"];
export type GatewayPolicyConditions = components["schemas"]["ModelGatewayPolicyConditions"];
export type GatewayPolicyActions = components["schemas"]["ModelGatewayPolicyActions"];
export type GatewayPolicyEffort = components["schemas"]["ModelGatewayPolicyEffort"];
export type GatewayPolicyCallerKind = components["schemas"]["ModelGatewayPolicyCallerKind"];
export type CreateGatewayPolicyRequest = components["schemas"]["CreateModelGatewayPolicyRequest"];
export type UpdateGatewayPolicyRequest = components["schemas"]["UpdateModelGatewayPolicyRequest"];
export type EvaluatePoliciesRequest = components["schemas"]["EvaluateModelGatewayPoliciesRequest"];
export type EvaluatePoliciesResponse =
  components["schemas"]["EvaluateModelGatewayPoliciesResponse"];
export type PolicyMatch = components["schemas"]["ModelGatewayPolicyMatch"];

/** 对账读取的后端记录范围（第 180 项，New API）；第一个是默认值。 */
export const RECONCILE_SCOPES = [
  "backend_user",
  "current_token",
] as const satisfies readonly ReconcileScope[];

export const PLUGIN_KEYS = ["opengent", "cliproxyapi", "litellm", "new-api", "sub2api"] as const;
export const POLICY_MODES = [
  "enforce",
  "audit_only",
] as const satisfies readonly GatewayPolicyMode[];
export const POLICY_EFFORTS = [
  "none",
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
] as const satisfies readonly GatewayPolicyEffort[];
export const POLICY_CALLER_KINDS = [
  "instance",
  "virtual_key",
] as const satisfies readonly GatewayPolicyCallerKind[];
export const UPSTREAM_PROVIDERS = ["anthropic", "openai", "gemini", "openai_compatible"] as const;
export const PROTOCOLS = ["chat", "responses", "anthropic"] as const;
export const ROUTE_STRATEGIES = [
  "order",
  "rotate",
  "weighted",
  "least_used",
  "fastest",
  "cheapest",
  "free_first",
  "free_cheapest",
  "small_context_first",
  "drain",
  "manual",
] as const satisfies readonly RouteStrategy[];
export const AFFINITY_MODES = [
  "auto",
  "session",
  "turn",
  "off",
  "strict",
] as const satisfies readonly RouteAffinityMode[];
export const SINK_MODES = ["sink", "keep"] as const satisfies readonly RouteSinkMode[];
export const AUTH_HEADERS = ["", "x-api-key", "bearer", "both"] as const;
export const REASONING_EFFORTS = ["low", "medium", "high", "xhigh", "max"] as const;
export const FIRST_TOKEN_PRESETS = [0, 30, 60, 120] as const;
export const PATIENCE_PRESETS = [0, 60, 120, 240] as const;

/** 与服务端 domain.MaxRouteWeight 一致：成员权重为 1–100 的整数。 */
export const MAX_ROUTE_WEIGHT = 100;
/** 与服务端 domain.MaxFirstTokenTimeoutSec / MaxPatienceSec / DecisionTimeout 一致。 */
export const MAX_FIRST_TOKEN_SEC = 600;
export const MAX_PATIENCE_SEC = 240;
export const MIN_DECISION_TIMEOUT_MS = 500;
export const MAX_DECISION_TIMEOUT_MS = 10000;
/** 与服务端 domain.MaxAccountConcurrency / MaxAccountRPM 一致。 */
export const MAX_ACCOUNT_CONCURRENCY = 1000;
export const MAX_ACCOUNT_RPM = 10000;

/** 成员权重是否有效（weighted 策略发布前要求）。 */
export function validWeight(w: number | undefined): boolean {
  const v = w ?? 1;
  return Number.isInteger(v) && v >= 1 && v <= MAX_ROUTE_WEIGHT;
}

/** 与服务端 domain.NormalizeModelSlug 一致：字母或数字开头，1–128 个字母、数字或 . _ : / @ + -。 */
export const MODEL_SLUG_RE = /^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$/;
/** 与服务端一致：1–256 个非空白字符，不含引号与反斜杠。 */
export const BACKEND_MODEL_RE = /^[^\s"\\]{1,256}$/;

/**
 * 与服务端 domain.NormalizeBaseURL 一致：http(s)、有主机，不带查询串、片段与用户信息，最长 512 个字符。回环、链路本地与
 * 云元数据地址由服务端拒绝。
 */
export function validGatewayURL(raw: string): boolean {
  if (raw.length > 512 || !/^https?:\/\/\S+$/.test(raw) || /[?#]/.test(raw)) return false;
  try {
    const u = new URL(raw);
    return u.host !== "" && u.username === "" && u.password === "";
  } catch {
    return false;
  }
}

/** 与服务端 domain.ValidateAPIKey 一致：1–4096 个字符，不含空白与控制字符（会进入环境变量与请求头）。 */
// oxlint-disable-next-line no-control-regex -- 与后端一致，拒绝空白与控制字符。
export const API_KEY_RE = /^[^\x00-\x20\x7f]{1,4096}$/;

const PAGE_SIZE = 50;

/**
 * 模型网关（plan-model-gateway-plugins.md §8）的 query key。全部以租户开头（AGENTS.md §4.5）；详情、版本与子资源各自
 * 独立前缀，写操作只失效受影响的 key。
 */
export const modelGatewayKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "model-gateway"] as const,
  presets: (tenant: string) => [...modelGatewayKeys.all(tenant), "presets"] as const,
  providers: (tenant: string) => [...modelGatewayKeys.all(tenant), "providers"] as const,
  provider: (tenant: string, id: string) =>
    [...modelGatewayKeys.all(tenant), "provider", id] as const,
  accounts: (tenant: string, provider: string) =>
    [...modelGatewayKeys.all(tenant), "accounts", provider] as const,
  models: (tenant: string, provider: string) =>
    [...modelGatewayKeys.all(tenant), "models", provider] as const,
  /** 在模型目录之下：目录变化（添加、停用）时一并失效"上游有、目录没有"。 */
  modelSync: (tenant: string, provider: string) =>
    [...modelGatewayKeys.models(tenant, provider), "sync"] as const,
  routeGroups: (tenant: string) => [...modelGatewayKeys.all(tenant), "route-groups"] as const,
  routeGroup: (tenant: string, id: string) =>
    [...modelGatewayKeys.all(tenant), "route-group", id] as const,
  routeGroupHealth: (tenant: string, id: string) =>
    [...modelGatewayKeys.routeGroup(tenant, id), "health"] as const,
  revisions: (tenant: string, id: string) =>
    [...modelGatewayKeys.all(tenant), "revisions", id] as const,
  /** 连接的有效能力（plan §6.1.1）。 */
  capabilities: (tenant: string, id: string) =>
    [...modelGatewayKeys.provider(tenant, id), "capabilities"] as const,
  /** 后端上报的额度 / 用量 / 倍率（实时读取，不缓存在服务端）。 */
  external: (
    tenant: string,
    id: string,
    kind: "quota" | "usage" | "pricing" | "routes" | "accounts" | "reconciliation",
  ) => [...modelGatewayKeys.provider(tenant, id), "external", kind] as const,
  /** 连接的异步操作（推理 Key 轮换，新的在前）。 */
  operations: (tenant: string, id: string) =>
    [...modelGatewayKeys.provider(tenant, id), "operations"] as const,
  operation: (tenant: string, id: string) =>
    [...modelGatewayKeys.all(tenant), "operation", id] as const,
  /** 插件目录（平台允许 / 禁止与本租户的启用状态）。 */
  plugins: (tenant: string) => [...modelGatewayKeys.all(tenant), "plugins"] as const,
  /** 租户级声明式模型网关策略规则（D-127）。 */
  policies: (tenant: string) => [...modelGatewayKeys.all(tenant), "policies"] as const,
};

/** 内置模型供应商与聚合中转站预设模板（静态列表，D-125）。 */
export const gatewayPresetsQuery = (tenant: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.presets(tenant),
    queryFn: () => api.modelGateway.listPresets(),
    staleTime: Infinity,
    retry: false,
  });

/** 本租户的模型网关插件目录（很小，不分页）。 */
export const gatewayPluginsQuery = (tenant: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.plugins(tenant),
    queryFn: () => api.modelGatewayPlugins.list(),
  });

export const gatewayProvidersPageQuery = (tenant: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.providers(tenant), "page", cursor ?? ""],
    queryFn: () =>
      api.modelGateway.listProviders({ query: { page_size: PAGE_SIZE, page_token: cursor } }),
  });

/** 全部供应商配置与连接（路由组成员选择、名称显示）。 */
export const allGatewayProvidersQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.providers(tenant), "all"],
    queryFn: () =>
      collect((page_token) =>
        api.modelGateway.listProviders({ query: { page_size: 200, page_token } }),
      ),
  });

export const gatewayProviderQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.provider(tenant, id),
    queryFn: () => api.modelGateway.getProvider({ path: { provider: id } }),
  });

/** 连接的有效能力（只读控制面数据，不调用后端）。 */
export const providerCapabilitiesQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.capabilities(tenant, id),
    queryFn: () => api.modelGateway.getProviderCapabilities({ path: { provider: id } }),
  });

/** 操作还没有结束（pending / running）。 */
export function operationInProgress(status: GatewayOperation["status"]): boolean {
  return status === "pending" || status === "running";
}

const OPERATION_POLL_MS = 2_000;

/** 连接最近的操作（只取第一页的前几条，新的在前）。 */
export const providerOperationsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.operations(tenant, id),
    queryFn: () =>
      api.modelGateway.listProviderOperations({ path: { provider: id }, query: { page_size: 5 } }),
  });

/** 单个操作；进行中时每 2 秒轮询，结束后停止（卸载时 TanStack Query 自动停止）。 */
export const gatewayOperationQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.operation(tenant, id),
    queryFn: () => api.modelGateway.getOperation({ path: { operation: id } }),
    refetchInterval: (q) =>
      q.state.data && operationInProgress(q.state.data.status) ? OPERATION_POLL_MS : false,
  });

// 后端上报的读取每次都访问外部后端（D9：不轮询，只在管理员打开页面或点击刷新时读取），因此不在窗口聚焦时重新读取、失败不重试。
const externalReadOptions = {
  refetchOnWindowFocus: false,
  retry: false,
  staleTime: 60_000,
} as const;

export const externalQuotaQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.external(tenant, id, "quota"),
    queryFn: () => api.modelGateway.getProviderExternalQuota({ path: { provider: id } }),
    ...externalReadOptions,
  });

/** 后端用量；requestId 筛选请求明细（New API 的 request_id，即尝试记录的 backend_trace_id）。 */
export const externalUsageQuery = (tenant: string, id: string, requestId = "") =>
  queryOptions({
    queryKey: [...modelGatewayKeys.external(tenant, id, "usage"), requestId],
    queryFn: () =>
      api.modelGateway.getProviderExternalUsage({
        path: { provider: id },
        query: requestId ? { request_id: requestId } : {},
      }),
    ...externalReadOptions,
  });

export const externalRoutesQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.external(tenant, id, "routes"),
    queryFn: () => api.modelGateway.getProviderExternalRoutes({ path: { provider: id } }),
    ...externalReadOptions,
  });

/** 后端的上游账户（accounts.read，dedicated 级别）：只有脱敏标签、供应商与状态等白名单字段。 */
export const externalAccountsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.external(tenant, id, "accounts"),
    queryFn: () => api.modelGateway.getProviderExternalAccounts({ path: { provider: id } }),
    ...externalReadOptions,
  });

/**
 * 对账报告（usage.reconcile，PR E.6）：按 UTC 日期范围实时比对后端记录与 OpenGent 账本。只在管理员点击"生成报告"时读取
 * （调用方停用 useQuery 的自动读取、用 fetchQuery 读取，失效缓存不会重读；产品决定 166）；离开后不保留（gcTime 0），回到同一范围时重新读取。
 */
export const reconciliationQuery = (tenant: string, id: string, from: string, to: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.external(tenant, id, "reconciliation"), from, to],
    queryFn: () =>
      api.modelGateway.getProviderReconciliation({ path: { provider: id }, query: { from, to } }),
    ...externalReadOptions,
    gcTime: 0,
  });

export const externalPricingQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.external(tenant, id, "pricing"),
    queryFn: () => api.modelGateway.getProviderExternalPricing({ path: { provider: id } }),
    ...externalReadOptions,
  });

export const gatewayAccountsQuery = (tenant: string, provider: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.accounts(tenant, provider), cursor ?? ""],
    queryFn: () =>
      api.modelGateway.listAccounts({
        path: { provider },
        query: { page_size: PAGE_SIZE, page_token: cursor },
      }),
  });

/** 一个供应商配置的全部账户（编辑器内联密钥列表使用，突破单页 50 条限制）。 */
export const allGatewayAccountsQuery = (tenant: string, provider: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.accounts(tenant, provider), "all"],
    queryFn: () =>
      collect((page_token) =>
        api.modelGateway.listAccounts({
          path: { provider },
          query: { page_size: 200, page_token },
        }),
      ),
  });

export const catalogEntriesQuery = (tenant: string, provider: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.models(tenant, provider), "page", cursor ?? ""],
    queryFn: () =>
      api.modelGateway.listModelCatalogEntries({
        path: { provider },
        query: { page_size: PAGE_SIZE, page_token: cursor },
      }),
  });

/** 一个供应商配置的全部模型目录条目（路由组成员选择）。 */
export const allCatalogEntriesQuery = (tenant: string, provider: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.models(tenant, provider), "all"],
    queryFn: () =>
      collect((page_token) =>
        api.modelGateway.listModelCatalogEntries({
          path: { provider },
          query: { page_size: 200, page_token },
        }),
      ),
  });

/** 连接的模型同步状态（上次同步与"上游有、目录没有"，服务端实时计算，不调用上游）。 */
export const modelSyncQuery = (tenant: string, provider: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.modelSync(tenant, provider),
    queryFn: () => api.modelGateway.getProviderModelSync({ path: { provider } }),
  });

export const routeGroupsPageQuery = (tenant: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.routeGroups(tenant), cursor ?? ""],
    queryFn: () =>
      api.modelRouteGroups.list({ query: { page_size: PAGE_SIZE, page_token: cursor } }),
  });

/** 租户下的全部模型路由组（供策略规则编辑器与干跑模拟器选择，避免单页 50 条截断）。 */
export const allRouteGroupsQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.routeGroups(tenant), "all"],
    queryFn: () =>
      collect((page_token) => api.modelRouteGroups.list({ query: { page_size: 200, page_token } })),
  });

export const routeGroupQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.routeGroup(tenant, id),
    queryFn: () => api.modelRouteGroups.get({ path: { route_group: id } }),
  });

/** 路由组已发布版本的成员与账户实时运行态（冷却、测速、并发与 RPM，D-125）。 */
export const routeGroupHealthQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.routeGroupHealth(tenant, id),
    queryFn: () => api.modelRouteGroups.getHealth({ path: { route_group: id } }),
    refetchOnWindowFocus: false,
    retry: false,
  });

export const routeRevisionsQuery = (tenant: string, id: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.revisions(tenant, id), "page", cursor ?? ""],
    queryFn: () =>
      api.modelRouteGroups.listRevisions({
        path: { route_group: id },
        query: { page_size: PAGE_SIZE, page_token: cursor },
      }),
  });

export const routeRevisionQuery = (tenant: string, id: string, revision: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.revisions(tenant, id), "detail", revision],
    queryFn: () => api.modelRouteGroups.getRevision({ path: { route_group: id, revision } }),
    staleTime: Infinity, // 发布版本不可变。
  });

/** 租户级声明式模型网关策略规则列表（按 priority ASC 游标分页，D-127）。 */
export const gatewayPoliciesQuery = (tenant: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.policies(tenant), "page", cursor ?? ""],
    queryFn: () =>
      api.modelGatewayPolicies.list({ query: { page_size: PAGE_SIZE, page_token: cursor } }),
  });

let draftMemberIdSeq = 0;

/** 为尚未落库的新增草稿成员分配稳定的临时 ID（服务端保存时重映射为 mrm_*，使手动选中与内容规则在重排时保持稳定）。 */
export function nextDraftMemberId(): string {
  draftMemberIdSeq += 1;
  return `draft_${draftMemberIdSeq}`;
}

/** 草稿成员 → 修改请求的成员（顺序即优先级；保留稳定 id、enabled 与 reasoning_effort）。 */
export function toMemberInput(m: RouteMember | RouteMemberInput): RouteMemberInput {
  return {
    ...(m.id ? { id: m.id } : {}),
    provider_id: m.provider_id,
    backend_model: m.backend_model,
    backend_route_ref: m.backend_route_ref || undefined,
    protocol: m.protocol,
    weight: m.weight,
    ...(m.enabled === false ? { enabled: false } : {}),
    ...(m.reasoning_effort ? { reasoning_effort: m.reasoning_effort } : {}),
  };
}

/** 两组成员是否相同（顺序、启用状态与推理强度敏感），用于判断草稿是否有未发布或未保存的修改。 */
export function sameMembers(
  a: readonly (RouteMember | RouteMemberInput)[],
  b: readonly (RouteMember | RouteMemberInput)[],
): boolean {
  const key = (m: RouteMember | RouteMemberInput) =>
    [
      m.provider_id,
      m.backend_model,
      m.backend_route_ref ?? "",
      m.protocol,
      m.weight ?? 1,
      m.enabled !== false ? "1" : "0",
      m.reasoning_effort ?? "",
    ].join("\u0000");
  return a.length === b.length && a.every((m, i) => key(m) === key(b[i]!));
}
