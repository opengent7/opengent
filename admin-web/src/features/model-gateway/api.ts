import { collect, type components } from "@opengent/sdk";
import { type QueryClient, type InvalidateQueryFilters, queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { tenantKeys } from "~/features/tenants/api";

export type GatewayProvider = components["schemas"]["ModelGatewayProvider"];
export type UpstreamCloudConfig = components["schemas"]["ModelGatewayUpstreamConfig"];
export type GatewayPreset = components["schemas"]["ModelGatewayPreset"];
export type GatewayPresetRegion = components["schemas"]["ModelGatewayPresetRegion"];
export type GatewayAccount = components["schemas"]["ModelGatewayAccount"];
export type GatewayDeviceSignin = components["schemas"]["ModelGatewayDeviceSignin"];
export type StartDeviceSigninRequest =
  components["schemas"]["StartModelGatewayDeviceSigninRequest"];
export type SubscriptionQuotaSnapshot = components["schemas"]["SubscriptionQuotaSnapshot"];
export type SubscriptionQuotaWindow = components["schemas"]["SubscriptionQuotaWindow"];

export function isSubscriptionUpstreamProvider(
  upstream?: string | null,
): upstream is "chatgpt" | "copilot" {
  return upstream === "chatgpt" || upstream === "copilot";
}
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
export type GlobalRouteHealthList = components["schemas"]["ModelRouteGroupGlobalHealthList"];
export type GlobalRouteHealthItem = components["schemas"]["ModelRouteGroupGlobalHealthItem"];
export type RouteMemberHealth = components["schemas"]["ModelRouteMemberHealth"];
export type RouteAccountHealth = components["schemas"]["ModelRouteAccountHealth"];
export type RouteCooldown = components["schemas"]["ModelRouteCooldown"];
export type ResetRouteCooldownRequest =
  components["schemas"]["ResetModelRouteGroupCooldownRequest"];
export type GatewayAccountLimits = components["schemas"]["ModelGatewayAccountLimits"];
export type RouteStrategy = components["schemas"]["ModelRouteStrategy"];
export type RouteAffinityMode = components["schemas"]["ModelRouteAffinityMode"];
export type RouteSinkMode = components["schemas"]["ModelRouteSinkMode"];
export type RouteContentRouting = components["schemas"]["ModelRouteContentRouting"];
export type RouteContentRule = components["schemas"]["ModelRouteContentRule"];
export type DetectProtocolsResponse = components["schemas"]["DetectModelGatewayProtocolsResponse"];
export type ProtocolProbeResult = components["schemas"]["ProtocolProbeResult"];
export type ModelProtocolProbeRow = components["schemas"]["ModelProtocolProbeRow"];
export type ProviderAuthHeader = NonNullable<GatewayProvider["auth_header"]>;
export type PluginKey = GatewayProvider["plugin_key"];
export type TenantPlugin = components["schemas"]["ModelGatewayTenantPlugin"];
export type PlatformPlugin = components["schemas"]["ModelGatewayPlatformPlugin"];
export type ProviderPlugin = components["schemas"]["ModelGatewayProviderPlugin"];
export type ProviderPluginList = components["schemas"]["ModelGatewayProviderPluginList"];
export type ProviderPluginCatalog = components["schemas"]["ModelGatewayProviderPluginCatalog"];
export type ProviderPluginCatalogEntry =
  components["schemas"]["ModelGatewayProviderPluginCatalogEntry"];
export type ProviderPluginAuthMethod =
  components["schemas"]["ModelGatewayProviderPluginAuthMethod"];
export type ProviderPluginOAuthStart = components["schemas"]["StartProviderPluginOAuthResponse"];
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
export type AccountQuota = components["schemas"]["ModelGatewayAccountQuota"];
export type Reconciliation = components["schemas"]["ModelGatewayReconciliation"];
export type ReconciliationReport = components["schemas"]["ModelGatewayReconciliationReport"];
export type ReconciliationDifference =
  components["schemas"]["ModelGatewayReconciliationDifference"];
export type ReconciliationFigures = components["schemas"]["ModelGatewayReconciliationFigures"];
export type ReconciliationDiffKind = ReconciliationDifference["kind"];
export type GatewayOperation = components["schemas"]["ModelGatewayOperation"];
export type ProviderDeletion = components["schemas"]["ModelGatewayProviderDeletion"];
export type ReconcileScope = NonNullable<GatewayProvider["reconcile_scope"]>;
export type GatewayPolicy = components["schemas"]["ModelGatewayPolicy"];
export type GatewayPolicyMode = components["schemas"]["ModelGatewayPolicyMode"];
export type GatewayPolicyConditions = components["schemas"]["ModelGatewayPolicyConditions"];
export type GatewayPolicyActions = components["schemas"]["ModelGatewayPolicyActions"];
export type GatewayPolicyEffort = components["schemas"]["ModelGatewayPolicyEffort"];
export type GatewayPolicyCallerKind = components["schemas"]["ModelGatewayPolicyCallerKind"];
export type CreateGatewayPolicyRequest = components["schemas"]["CreateModelGatewayPolicyRequest"];
export type EvaluatePoliciesResponse =
  components["schemas"]["EvaluateModelGatewayPoliciesResponse"];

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
export const UPSTREAM_PROVIDERS = [
  "anthropic",
  "openai",
  "gemini",
  "openai_compatible",
  "bedrock",
  "vertex",
  "azure",
  "magpie_plugin",
  "chatgpt",
  "copilot",
] as const;
export const PROTOCOLS = ["chat", "responses", "anthropic", "gemini"] as const;
export const CORE_ROUTE_STRATEGIES = [
  "order",
  "weighted",
  "rotate",
  "manual",
] as const satisfies readonly RouteStrategy[];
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
  "smart",
  "pace",
  "pace_drain",
  "free_expiring",
  "manual",
] as const satisfies readonly RouteStrategy[];
export const ADVANCED_ROUTE_STRATEGIES = ROUTE_STRATEGIES.filter(
  (s) => !(CORE_ROUTE_STRATEGIES as readonly string[]).includes(s),
);
export const AFFINITY_MODES = [
  "auto",
  "session",
  "turn",
  "off",
  "strict",
] as const satisfies readonly RouteAffinityMode[];
export const SINK_MODES = ["sink", "keep"] as const satisfies readonly RouteSinkMode[];
export const AUTH_HEADERS = [
  "",
  "x-api-key",
  "x-goog-api-key",
  "bearer",
  "api-key",
  "both",
] as const;
export const REASONING_EFFORTS = ["low", "medium", "high", "xhigh", "max"] as const;
export const FIRST_TOKEN_PRESETS = [0, 30, 60, 120] as const;
export const PATIENCE_PRESETS = [0, 60, 120, 240] as const;

export const MAX_ROUTE_WEIGHT = 100;
export const MAX_FIRST_TOKEN_SEC = 600;
export const MAX_PATIENCE_SEC = 240;
export const MIN_DECISION_TIMEOUT_MS = 500;
export const MAX_DECISION_TIMEOUT_MS = 10000;
export const MAX_ACCOUNT_CONCURRENCY = 1000;
export const MAX_ACCOUNT_RPM = 10000;

export function validWeight(w: number | undefined): boolean {
  const v = w ?? 1;
  return Number.isInteger(v) && v >= 1 && v <= MAX_ROUTE_WEIGHT;
}

export const MODEL_SLUG_RE = /^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$/;
export const BACKEND_MODEL_RE = /^[^\s"\\]{1,256}$/;

export function validGatewayURL(raw: string): boolean {
  if (raw.length > 512 || !/^https?:\/\/\S+$/.test(raw) || /[?#]/.test(raw)) return false;
  try {
    const u = new URL(raw);
    return u.host !== "" && u.username === "" && u.password === "";
  } catch {
    return false;
  }
}

// oxlint-disable-next-line no-control-regex -- 与后端一致，拒绝空白与控制字符。
export const API_KEY_RE = /^[^\x00-\x20\x7f]{1,4096}$/;

const PAGE_SIZE = 50;

export const modelGatewayKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "model-gateway"] as const,
  presets: (tenant: string) => [...modelGatewayKeys.all(tenant), "presets"] as const,
  providers: (tenant: string) => [...modelGatewayKeys.all(tenant), "providers"] as const,
  provider: (tenant: string, id: string) =>
    [...modelGatewayKeys.all(tenant), "provider", id] as const,
  providerDeletePreview: (tenant: string, id: string, openSeq: number) =>
    [...modelGatewayKeys.provider(tenant, id), "delete-preview", openSeq] as const,
  accounts: (tenant: string, provider: string) =>
    [...modelGatewayKeys.all(tenant), "accounts", provider] as const,
  models: (tenant: string, provider: string) =>
    [...modelGatewayKeys.all(tenant), "models", provider] as const,
  modelSync: (tenant: string, provider: string) =>
    [...modelGatewayKeys.models(tenant, provider), "sync"] as const,
  routeGroups: (tenant: string) => [...modelGatewayKeys.all(tenant), "route-groups"] as const,
  routeGroupDetails: (tenant: string) => [...modelGatewayKeys.all(tenant), "route-group"] as const,
  routeGroup: (tenant: string, id: string) =>
    [...modelGatewayKeys.all(tenant), "route-group", id] as const,
  routeGroupHealth: (tenant: string, id: string) =>
    [...modelGatewayKeys.routeGroup(tenant, id), "health"] as const,
  globalHealth: (tenant: string) => [...modelGatewayKeys.all(tenant), "global-health"] as const,
  allRevisions: (tenant: string) => [...modelGatewayKeys.all(tenant), "revisions"] as const,
  revisions: (tenant: string, id: string) =>
    [...modelGatewayKeys.all(tenant), "revisions", id] as const,
  capabilities: (tenant: string, id: string) =>
    [...modelGatewayKeys.provider(tenant, id), "capabilities"] as const,
  external: (
    tenant: string,
    id: string,
    kind: "quota" | "usage" | "pricing" | "routes" | "accounts" | "reconciliation",
  ) => [...modelGatewayKeys.provider(tenant, id), "external", kind] as const,
  operations: (tenant: string, id: string) =>
    [...modelGatewayKeys.provider(tenant, id), "operations"] as const,
  operation: (tenant: string, id: string) =>
    [...modelGatewayKeys.all(tenant), "operation", id] as const,
  plugins: (tenant: string) => [...modelGatewayKeys.all(tenant), "plugins"] as const,
  providerPlugins: (tenant: string) =>
    [...modelGatewayKeys.all(tenant), "provider-plugins"] as const,
  providerPluginCatalogAll: (tenant: string) =>
    [...modelGatewayKeys.all(tenant), "provider-plugins", "catalog"] as const,
  providerPluginCatalog: (tenant: string, q?: string) =>
    [...modelGatewayKeys.providerPluginCatalogAll(tenant), q ?? ""] as const,
  deviceSignin: (tenant: string, id: string) =>
    [...modelGatewayKeys.all(tenant), "device-signin", id] as const,
  policies: (tenant: string) => [...modelGatewayKeys.all(tenant), "policies"] as const,
};

export function catalogRouteFilters(
  client: QueryClient,
  tenant: string,
  provider: string,
): InvalidateQueryFilters[] {
  const affected = (id: string) => {
    const group = client.getQueryData<RouteGroup>(modelGatewayKeys.routeGroup(tenant, id));
    return (
      !group ||
      group.managed_mode === "auto" ||
      group.members?.some((member) => member.provider_id === provider) ||
      group.content_routing?.decision_model?.provider_id === provider
    );
  };
  return [
    { queryKey: modelGatewayKeys.routeGroups(tenant) },
    { queryKey: modelGatewayKeys.globalHealth(tenant) },
    {
      queryKey: modelGatewayKeys.routeGroupDetails(tenant),
      predicate: ({ queryKey }) => affected(String(queryKey[4])),
    },
    {
      queryKey: modelGatewayKeys.allRevisions(tenant),
      predicate: ({ queryKey }) => queryKey[5] === "page" && affected(String(queryKey[4])),
    },
  ];
}

export const gatewayPresetsQuery = (tenant: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.presets(tenant),
    queryFn: ({ signal }) =>
      api.modelGateway.listPresets({ headers: { "X-OpenGent-Tenant": tenant }, signal }),
    staleTime: Infinity,
    retry: false,
  });

export const gatewayPluginsQuery = (tenant: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.plugins(tenant),
    queryFn: ({ signal }) =>
      api.modelGatewayPlugins.list({ headers: { "X-OpenGent-Tenant": tenant }, signal }),
  });

export const providerPluginsQuery = (tenant: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.providerPlugins(tenant),
    queryFn: ({ signal }) =>
      api.modelGatewayPlugins.listModelGatewayProviderPlugins({
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
  });

export const providerPluginCatalogQuery = (tenant: string, q?: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.providerPluginCatalog(tenant, q),
    queryFn: ({ signal }) =>
      api.modelGatewayPlugins.listModelGatewayProviderPluginCatalog({
        headers: { "X-OpenGent-Tenant": tenant },
        query: q?.trim() ? { q: q.trim() } : undefined,
        signal,
      }),
    staleTime: 60_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const gatewayProvidersPageQuery = (tenant: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.providers(tenant), "page", cursor ?? ""],
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
    queryFn: ({ signal }) =>
      api.modelGateway.listProviders({
        headers: { "X-OpenGent-Tenant": tenant },
        query: { page_size: PAGE_SIZE, page_token: cursor },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const allGatewayProvidersQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.providers(tenant), "all"],
    queryFn: ({ signal }) =>
      collect((page_token) =>
        api.modelGateway.listProviders({
          headers: { "X-OpenGent-Tenant": tenant },
          query: { page_size: 200, page_token },
          signal,
        }),
      ),
  });

export const gatewayProviderQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.provider(tenant, id),
    queryFn: ({ signal }) =>
      api.modelGateway.getProvider({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: id },
        signal,
      }),
  });

export const providerCapabilitiesQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.capabilities(tenant, id),
    queryFn: ({ signal }) =>
      api.modelGateway.getProviderCapabilities({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: id },
        signal,
      }),
  });

export function operationInProgress(status: GatewayOperation["status"]): boolean {
  return status === "pending" || status === "running";
}

const OPERATION_POLL_MS = 2_000;

export const providerOperationsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.operations(tenant, id),
    queryFn: ({ signal }) =>
      api.modelGateway.listProviderOperations({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: id },
        query: { page_size: 5 },
        signal,
      }),
  });

export const gatewayOperationQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.operation(tenant, id),
    queryFn: ({ signal }) =>
      api.modelGateway.getOperation({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { operation: id },
        signal,
      }),
    refetchInterval: (q) =>
      backoffPollInterval(
        q.state.data && operationInProgress(q.state.data.status) ? OPERATION_POLL_MS : false,
        q,
      ),
  });

const externalReadOptions = {
  refetchOnWindowFocus: false,
  retry: false,
  staleTime: 60_000,
} as const;

export const externalQuotaQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.external(tenant, id, "quota"),
    queryFn: ({ signal }) =>
      api.modelGateway.getProviderExternalQuota({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: id },
        signal,
      }),
    ...externalReadOptions,
  });

export const externalUsageQuery = (tenant: string, id: string, requestId = "") =>
  queryOptions({
    queryKey: [...modelGatewayKeys.external(tenant, id, "usage"), requestId],
    queryFn: ({ signal }) =>
      api.modelGateway.getProviderExternalUsage({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: id },
        query: requestId ? { request_id: requestId } : {},
        signal,
      }),
    ...externalReadOptions,
  });

export const externalRoutesQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.external(tenant, id, "routes"),
    queryFn: ({ signal }) =>
      api.modelGateway.getProviderExternalRoutes({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: id },
        signal,
      }),
    ...externalReadOptions,
  });

export const externalAccountsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.external(tenant, id, "accounts"),
    queryFn: ({ signal }) =>
      api.modelGateway.getProviderExternalAccounts({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: id },
        signal,
      }),
    ...externalReadOptions,
  });

export const reconciliationQuery = (tenant: string, id: string, from: string, to: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.external(tenant, id, "reconciliation"), from, to],
    queryFn: ({ signal }) =>
      api.modelGateway.getProviderReconciliation({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: id },
        query: { from, to },
        signal,
      }),
    ...externalReadOptions,
    gcTime: 0,
  });

export const externalPricingQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.external(tenant, id, "pricing"),
    queryFn: ({ signal }) =>
      api.modelGateway.getProviderExternalPricing({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: id },
        signal,
      }),
    ...externalReadOptions,
  });

export const gatewayAccountsQuery = (tenant: string, provider: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.accounts(tenant, provider), cursor ?? ""],
    placeholderData: keepPreviousPage(modelGatewayKeys.accounts(tenant, provider)),
    queryFn: ({ signal }) =>
      api.modelGateway.listAccounts({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider },
        query: { page_size: PAGE_SIZE, page_token: cursor },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const allGatewayAccountsQuery = (tenant: string, provider: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.accounts(tenant, provider), "all"],
    queryFn: ({ signal }) =>
      collect((page_token) =>
        api.modelGateway.listAccounts({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { provider },
          query: { page_size: 200, page_token },
          signal,
        }),
      ),
  });

export const catalogEntriesQuery = (tenant: string, provider: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.models(tenant, provider), "page", cursor ?? ""],
    placeholderData: keepPreviousPage(modelGatewayKeys.models(tenant, provider)),
    queryFn: ({ signal }) =>
      api.modelGateway.listModelCatalogEntries({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider },
        query: { page_size: PAGE_SIZE, page_token: cursor },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const allCatalogEntriesQuery = (
  tenant: string,
  provider: string,
  enqueue?: (signal: AbortSignal, load: () => Promise<CatalogEntry[]>) => Promise<CatalogEntry[]>,
) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.models(tenant, provider), "all"],
    queryFn: ({ signal }) => {
      const load = () =>
        collect((page_token) =>
          api.modelGateway.listModelCatalogEntries({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { provider },
            query: { page_size: 200, page_token },
            signal,
          }),
        );
      return enqueue ? enqueue(signal, load) : load();
    },
  });

export const modelSyncQuery = (tenant: string, provider: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.modelSync(tenant, provider),
    queryFn: ({ signal }) =>
      api.modelGateway.getProviderModelSync({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider },
        signal,
      }),
  });

export const routeGroupsPageQuery = (tenant: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.routeGroups(tenant), cursor ?? ""],
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
    queryFn: ({ signal }) =>
      api.modelRouteGroups.list({
        headers: { "X-OpenGent-Tenant": tenant },
        query: { page_size: PAGE_SIZE, page_token: cursor },
        signal,
      }),
  });

export const routeGroupsProbeQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.routeGroups(tenant), "probe"],
    queryFn: ({ signal }) =>
      api.modelRouteGroups.list({
        headers: { "X-OpenGent-Tenant": tenant },
        query: { page_size: 20 },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const allRouteGroupsQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.routeGroups(tenant), "all"],
    queryFn: ({ signal }) =>
      collect((page_token) =>
        api.modelRouteGroups.list({
          headers: { "X-OpenGent-Tenant": tenant },
          query: { page_size: 200, page_token },
          signal,
        }),
      ),
  });

export const routeGroupQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.routeGroup(tenant, id),
    queryFn: ({ signal }) =>
      api.modelRouteGroups.get({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: id },
        signal,
      }),
  });

export const routeGroupHealthQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.routeGroupHealth(tenant, id),
    queryFn: ({ signal }) =>
      api.modelRouteGroups.getHealth({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: id },
        signal,
      }),
    refetchOnWindowFocus: false,
    retry: false,
  });

export const globalRouteHealthQuery = (tenant: string) =>
  queryOptions({
    queryKey: modelGatewayKeys.globalHealth(tenant),
    queryFn: ({ signal }) =>
      api.modelRouteGroups.listHealth({ headers: { "X-OpenGent-Tenant": tenant }, signal }),
    refetchOnWindowFocus: false,
    retry: false,
  });

export const routeRevisionsQuery = (tenant: string, id: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.revisions(tenant, id), "page", cursor ?? ""],
    placeholderData: keepPreviousPage(modelGatewayKeys.revisions(tenant, id)),
    queryFn: ({ signal }) =>
      api.modelRouteGroups.listRevisions({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: id },
        query: { page_size: PAGE_SIZE, page_token: cursor },
        signal,
      }),
  });

export const routeRevisionQuery = (tenant: string, id: string, revision: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.revisions(tenant, id), "detail", revision],
    queryFn: ({ signal }) =>
      api.modelRouteGroups.getRevision({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: id, revision },
        signal,
      }),
    staleTime: Infinity,
  });

export const gatewayPoliciesQuery = (tenant: string, cursor?: string) =>
  queryOptions({
    queryKey: [...modelGatewayKeys.policies(tenant), "page", cursor ?? ""],
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
    queryFn: ({ signal }) =>
      api.modelGatewayPolicies.list({
        headers: { "X-OpenGent-Tenant": tenant },
        query: { page_size: PAGE_SIZE, page_token: cursor },
        signal,
      }),
  });

let draftMemberIdSeq = 0;

export function nextDraftMemberId(): string {
  draftMemberIdSeq += 1;
  return `draft_${draftMemberIdSeq}`;
}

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
