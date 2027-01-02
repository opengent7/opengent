import { type components, OpenGentApiError } from "@opengent/sdk";
import { keepPreviousData, queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";

import { runtimeCatalogQuery, runtimeCatalogKey } from "~/api/runtimes";
import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { tenantKeys } from "~/features/tenants/api";
import { meKeys } from "~/features/auth/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export type PlatformTrendDays = 7 | 30;

export const platformKeys = {
  all: ["platform"] as const,
  overviewAll: () => [...platformKeys.all, "overview"] as const,
  overview: (tz: string, days: PlatformTrendDays) =>
    [...platformKeys.all, "overview", { tz, days }] as const,
  tenants: () => [...platformKeys.all, "tenants"] as const,
  tenantPage: (cursor?: string, q?: string, status?: string, planId?: string) =>
    [...platformKeys.tenants(), "page", cursor ?? "", q ?? "", status ?? "", planId ?? ""] as const,
  suspendedTenants: () => [...platformKeys.tenants(), "suspended"] as const,
  plans: () => [...platformKeys.all, "plans"] as const,
  poolGrants: () => [...platformKeys.all, "pool-grants"] as const,
  projects: (f: object) => [...platformKeys.all, "projects", f] as const,
  users: (f: object) => [...platformKeys.all, "users", f] as const,
  rollouts: () => [...platformKeys.all, "runtime-rollouts"] as const,
  rolloutsPage: (cursor?: string) => [...platformKeys.rollouts(), "page", cursor ?? ""] as const,
  rolloutsActive: (ids: readonly string[]) =>
    [...platformKeys.rollouts(), "active", ids.join(",")] as const,
  cliOverrides: () => [...platformKeys.all, "runtime-cli-overrides"] as const,
  runtimes: () => runtimeCatalogKey,
  runtimeRegistrationSettings: () =>
    [...platformKeys.all, "runtime-registration-settings"] as const,
  t3Policy: () => [...platformKeys.all, "t3-policy"] as const,
  providerPolicy: () => [...platformKeys.all, "provider-policy"] as const,
  agentPackageSettings: () => [...platformKeys.all, "agent-package-settings"] as const,
  settings: () => [...platformKeys.all, "settings"] as const,
  sandboxDriverSettings: () => [...platformKeys.all, "sandbox-driver-settings"] as const,
  multiCloudRollout: () => [...platformKeys.all, "multi-cloud-rollout"] as const,
  imageBuild: () => [...platformKeys.all, "image-build-settings"] as const,
  imageBuilds: (f: object) => [...platformKeys.all, "image-builds", f] as const,
  modelGatewayPlugins: () => [...platformKeys.all, "model-gateway-plugins"] as const,
  signupRequests: () => [...platformKeys.all, "signup-requests"] as const,
  verifications: (version: string) =>
    [...platformKeys.runtimes(), version, "verifications"] as const,
};

export const catalogKeys = {
  agents: () => ["catalog", "agents"] as const,
  versions: (agent: string) => ["catalog", "agents", agent, "versions"] as const,
  resolutionPreviewAll: (agent: string) =>
    ["catalog", "agents", agent, "resolution-preview"] as const,
  resolutionPreview: (agent: string, range?: string) =>
    ["catalog", "agents", agent, "resolution-preview", range ?? ""] as const,
  providers: () => ["catalog", "providers"] as const,
};

export const tenantPageQuery = (
  cursor?: string,
  q?: string,
  status?: "active" | "suspended" | "deleting",
  planId?: string,
) =>
  queryOptions({
    queryKey: platformKeys.tenantPage(cursor, q, status, planId),
    queryFn: ({ signal }) =>
      api.tenants.list({
        query: {
          page_size: 50,
          page_token: cursor,
          ...(q ? { q } : {}),
          ...(status ? { status } : {}),
          ...(planId ? { plan_id: planId } : {}),
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousData,
  });

export const platformOverviewQuery = (tz: string, days: PlatformTrendDays = 7) =>
  queryOptions({
    queryKey: platformKeys.overview(tz, days),
    queryFn: ({ signal }) => api.platform.getOverview({ query: { days, tz }, signal }),
    refetchInterval: (q) => backoffPollInterval(30_000, q),
    placeholderData: keepPreviousData,
  });

export const suspendedTenantsQuery = () =>
  queryOptions({
    queryKey: platformKeys.suspendedTenants(),
    queryFn: ({ signal }) =>
      api.tenants.list({
        query: { page_size: 20, status: "suspended", include_total: true },
        signal,
      }),
    staleTime: 30_000,
  });

const TENANTS_BY_ID_BATCH = 200;
export const PLATFORM_BATCH_CONCURRENCY = 6;

async function mapWithConcurrency<T, R>(
  items: readonly T[],
  limit: number,
  fn: (item: T) => Promise<R>,
): Promise<R[]> {
  if (items.length === 0) return [];
  const results = new Array<R>(items.length);
  let nextIndex = 0;
  const workers = Array.from({ length: Math.min(limit, items.length) }, async () => {
    while (nextIndex < items.length) {
      const current = nextIndex;
      nextIndex += 1;
      results[current] = await fn(items[current]!);
    }
  });
  await Promise.all(workers);
  return results;
}

const tenantsByIdQuery = (ids: readonly (string | undefined | null)[]) => {
  const unique = [...new Set(ids.filter((id): id is string => Boolean(id)))].sort();
  return queryOptions({
    queryKey: [...platformKeys.tenants(), "byId", unique] as const,
    queryFn: async ({ signal }) => {
      const batches: string[][] = [];
      for (let i = 0; i < unique.length; i += TENANTS_BY_ID_BATCH) {
        batches.push(unique.slice(i, i + TENANTS_BY_ID_BATCH));
      }
      const pages = await mapWithConcurrency(batches, PLATFORM_BATCH_CONCURRENCY, (id) =>
        api.tenants.list({ query: { id, page_size: TENANTS_BY_ID_BATCH }, signal }),
      );
      return pages.flatMap((p) => p.items);
    },
    enabled: unique.length > 0,
    staleTime: 60_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousData,
  });
};

export function useTenantNames(ids: readonly (string | undefined | null)[], enabled = true) {
  const query = useQuery({ ...tenantsByIdQuery(ids), ...(enabled ? {} : { enabled: false }) });
  const byId = new Map((query.data ?? []).map((x) => [x.id, x]));
  return {
    query,
    tenant: (id: string | undefined | null) => (id ? byId.get(id) : undefined),
    name: (id: string | undefined | null, fallback?: string) =>
      (id ? byId.get(id)?.name : undefined) ?? fallback ?? id ?? "",
  };
}

export const plansQuery = () =>
  queryOptions({
    queryKey: platformKeys.plans(),
    queryFn: ({ signal }) => api.plans.list({ signal }),
  });

export const poolGrantsQuery = () =>
  queryOptions({
    queryKey: platformKeys.poolGrants(),
    queryFn: ({ signal }) => api.poolGrants.list({ signal }),
  });

export const imageBuildSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.imageBuild(),
    queryFn: ({ signal }) => api.platform.getImageBuildSettings({ signal }),
  });

export const platformGatewayPluginsQuery = () =>
  queryOptions({
    queryKey: platformKeys.modelGatewayPlugins(),
    queryFn: ({ signal }) => api.modelGatewayPlugins.listPlatform({ signal }),
  });

export const runtimesQuery = () =>
  queryOptions({
    ...runtimeCatalogQuery(),
    refetchInterval: (q) =>
      backoffPollInterval(
        q.state.data?.items.some(
          (r) =>
            r.latest_verification?.status === "pending" ||
            r.latest_verification?.status === "running",
        )
          ? 15_000
          : false,
        q,
      ),
  });

export const runtimeCliOverridesQuery = () =>
  queryOptions({
    queryKey: platformKeys.cliOverrides(),
    queryFn: ({ signal }) => api.platform.listRuntimeCliOverrides({ signal }),
  });

export const runtimeRegistrationSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.runtimeRegistrationSettings(),
    queryFn: ({ signal }) => api.platform.getRuntimeRegistrationSettings({ signal }),
  });

export const platformT3PolicyQuery = () =>
  queryOptions({
    queryKey: platformKeys.t3Policy(),
    queryFn: ({ signal }) => api.platform.getT3Policy({ signal }),
  });

export const platformProviderPolicyQuery = () =>
  queryOptions({
    queryKey: platformKeys.providerPolicy(),
    queryFn: ({ signal }) => api.platform.getProviderPolicy({ signal }),
  });

export const agentPackageSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.agentPackageSettings(),
    queryFn: ({ signal }) => api.platform.getAgentPackageSettings({ signal }),
  });

export const providerDefinitionsQuery = () =>
  queryOptions({
    queryKey: catalogKeys.providers(),
    queryFn: ({ signal }) => api.providers.listDefinitions({ signal }),
    staleTime: 60_000,
  });

export const signupRequestsQuery = (
  status?: components["schemas"]["SignupRequestRecord"]["status"],
  cursor?: string,
) =>
  queryOptions({
    queryKey: [...platformKeys.signupRequests(), { status, cursor }],
    placeholderData: keepPreviousData,
    queryFn: ({ signal }) =>
      api.platform.listSignupRequests({
        query: { status, page_size: 50, page_token: cursor },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const runtimeVerificationsPageQuery = (version: string, cursor?: string) =>
  queryOptions({
    queryKey: [...platformKeys.verifications(version), "page", cursor ?? ""] as const,
    queryFn: ({ signal }) =>
      api.runtimes.listVerifications({
        path: { runtime_version: version },
        query: { page_size: 100, ...(cursor ? { page_token: cursor } : {}) },
        signal,
      }),
    placeholderData: keepPreviousData,
    gcTime: LIST_QUERY_GC_TIME_MS,
    refetchInterval: (q) =>
      backoffPollInterval(
        cursor === undefined &&
          q.state.data?.items.some((v) => v.status === "pending" || v.status === "running")
          ? 15_000
          : false,
        q,
      ),
  });

export const runtimeVerificationsQuery = (version: string) =>
  queryOptions({
    queryKey: platformKeys.verifications(version),
    queryFn: async ({ signal }) => {
      const page = await api.runtimes.listVerifications({
        path: { runtime_version: version },
        query: { page_size: 100 },
        signal,
      });
      return page.items;
    },
    refetchInterval: (q) =>
      backoffPollInterval(
        q.state.data?.some((v) => v.status === "pending" || v.status === "running")
          ? 15_000
          : false,
        q,
      ),
  });

export const verificationProjectsQuery = (tenantId: string, q = "") =>
  queryOptions({
    queryKey: [...platformKeys.all, "verification", "projects", tenantId, q] as const,
    queryFn: ({ signal }) =>
      api.platform.listProjects({
        query: {
          tenant_id: tenantId,
          status: "active",
          page_size: 20,
          ...(q ? { q } : {}),
        },
        signal,
      }),
    enabled: Boolean(tenantId),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const verificationProjectQuery = (tenantId: string, projectId: string) =>
  queryOptions({
    queryKey: [...platformKeys.all, "verification", "project", tenantId, projectId] as const,
    queryFn: ({ signal }) =>
      api.projects.get({
        headers: { "X-OpenGent-Tenant": tenantId },
        path: { project: projectId },
        signal,
      }),
    enabled: Boolean(tenantId && projectId),
  });

export const verificationMembersQuery = (tenantId: string, q: string) =>
  queryOptions({
    queryKey: [...platformKeys.all, "verification", "members", tenantId, q],
    queryFn: ({ signal }) =>
      api.members.listTenant({
        path: { tenant: tenantId },
        query: { page_size: 20, ...(q ? { q } : {}) },
        signal,
      }),
    enabled: Boolean(tenantId),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const verificationOwnerQuery = (tenantId: string, userId: string) =>
  queryOptions({
    queryKey: [...platformKeys.all, "verification", "owner", tenantId, userId],
    queryFn: ({ signal }) =>
      api.members.listTenant({
        path: { tenant: tenantId },
        query: { user_id: [userId], page_size: 1 },
        signal,
      }),
    enabled: Boolean(tenantId && userId),
  });

export const verificationProjectMembersQuery = (tenantId: string, projectId: string, q: string) =>
  queryOptions({
    queryKey: [...platformKeys.all, "verification", "project-members", tenantId, projectId, q],
    queryFn: ({ signal }) =>
      api.projects.listMembers({
        headers: { "X-OpenGent-Tenant": tenantId },
        path: { project: projectId },
        query: { page_size: 20, ...(q ? { q } : {}) },
        signal,
      }),
    enabled: Boolean(tenantId && projectId),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const verificationProjectOwnerQuery = (
  tenantId: string,
  projectId: string,
  userId: string,
) =>
  queryOptions({
    queryKey: [...platformKeys.all, "verification", "project-owner", tenantId, projectId, userId],
    queryFn: ({ signal }) =>
      api.projects.listMembers({
        headers: { "X-OpenGent-Tenant": tenantId },
        path: { project: projectId },
        query: { user_id: [userId], page_size: 1 },
        signal,
      }),
    enabled: Boolean(tenantId && projectId && userId),
  });

export const verificationInstanceClassesQuery = (tenantId: string, projectId?: string) =>
  queryOptions({
    queryKey: [...platformKeys.all, "verification", "instance-classes", tenantId, projectId ?? ""],
    queryFn: ({ signal }) =>
      api.instanceClasses.list({
        query: projectId ? { project_id: projectId } : undefined,
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
    enabled: Boolean(tenantId),
  });

export const agentsQuery = () =>
  queryOptions({
    queryKey: catalogKeys.agents(),
    queryFn: ({ signal }) => api.agents.list({ signal }),
  });

type AgentVersion = components["schemas"]["AgentVersion"];

export function artifactsInProgress(items: AgentVersion[] | undefined): boolean {
  return (items ?? []).some((v) =>
    (v.artifacts ?? []).some((a) => a.status === "pending" || a.status === "fetching"),
  );
}

export const agentVersionsQuery = (agent: string) =>
  queryOptions({
    queryKey: catalogKeys.versions(agent),
    queryFn: ({ signal }) => api.agents.listVersions({ path: { agent }, signal }),
    refetchInterval: (query) =>
      backoffPollInterval(
        artifactsInProgress(query.state.data?.items as AgentVersion[] | undefined) ? 5_000 : false,
        query,
      ),
  });

export const agentResolutionPreviewQuery = (agent: string, range?: string) =>
  queryOptions({
    queryKey: catalogKeys.resolutionPreview(agent, range),
    queryFn: ({ signal }) =>
      api.agents.previewVersionResolution({
        path: { agent },
        query: range !== undefined ? { range } : undefined,
        signal,
      }),
    placeholderData: keepPreviousData,
  });

export async function uploadAgentArtifact(
  agent: string,
  version: string,
  platform: components["schemas"]["AgentArtifact"]["platform"],
  file: File,
): Promise<components["schemas"]["AgentArtifact"]> {
  const { data, error, response } = await (
    api.raw.PUT as unknown as (
      p: string,
      init: Record<string, unknown>,
    ) => Promise<{ data?: unknown; error?: unknown; response: Response }>
  )("/agents/{agent}/versions/{version}/artifacts/{platform}", {
    params: { path: { agent, version, platform } },
    body: file,
    bodySerializer: (b: unknown) => b,
    headers: { "Content-Type": "application/gzip" },
  });
  if (error !== undefined || !response.ok)
    throw await OpenGentApiError.fromResponse(response, error);
  return data as components["schemas"]["AgentArtifact"];
}

export const systemSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.settings(),
    queryFn: ({ signal }) => api.platform.getSystemSettings({ signal }),
  });

export const sandboxDriverSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.sandboxDriverSettings(),
    queryFn: ({ signal }) => api.platform.getSandboxDriverSettings({ signal }),
  });

export const multiCloudRolloutQuery = () =>
  queryOptions({
    queryKey: platformKeys.multiCloudRollout(),
    queryFn: ({ signal }) => api.platform.getMultiCloudRollout({ signal }),
  });

export const ROLLOUT_POLL_INTERVAL_MS = 15_000;
export const ROLLOUT_PAGE_SIZE = 50;
export const ROLLOUT_DETAIL_POLL_THRESHOLD = 5;

export function isRolloutActive(rollout: components["schemas"]["RuntimeRollout"]): boolean {
  return (
    rollout.status === "active" ||
    rollout.status === "paused" ||
    rollout.rollback_status === "rolling_back"
  );
}

export function isRolloutPolling(rollout: components["schemas"]["RuntimeRollout"]): boolean {
  return rollout.status === "active" || rollout.rollback_status === "rolling_back";
}

export const rolloutsQuery = (cursor?: string) =>
  queryOptions({
    queryKey: platformKeys.rolloutsPage(cursor),
    queryFn: ({ signal }) =>
      api.runtimes.listRollouts({
        query: {
          page_size: ROLLOUT_PAGE_SIZE,
          ...(cursor ? { page_token: cursor } : {}),
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousData,
    refetchInterval: (q) => {
      const pollingCount = (q.state.data?.items ?? []).filter(isRolloutPolling).length;
      return backoffPollInterval(
        pollingCount > ROLLOUT_DETAIL_POLL_THRESHOLD ? ROLLOUT_POLL_INTERVAL_MS : false,
        q,
      );
    },
  });

export const activeRolloutsPollQuery = (
  ids: readonly string[],
  initialData?: readonly components["schemas"]["RuntimeRollout"][],
  initialDataUpdatedAt?: number,
) =>
  queryOptions({
    queryKey: platformKeys.rolloutsActive(ids),
    queryFn: ({ signal }) =>
      mapWithConcurrency(ids, PLATFORM_BATCH_CONCURRENCY, (rollout) =>
        api.runtimes.getRollout({ path: { rollout }, signal }),
      ),
    enabled: ids.length > 0,
    initialData: initialData && initialData.length > 0 ? [...initialData] : undefined,
    initialDataUpdatedAt: initialData && initialData.length > 0 ? initialDataUpdatedAt : undefined,
    staleTime: ROLLOUT_POLL_INTERVAL_MS,
    refetchOnWindowFocus: false,
    refetchInterval: (q) => {
      const latest =
        q.state.data && q.state.dataUpdatedAt > (initialDataUpdatedAt ?? 0)
          ? q.state.data
          : initialData;
      return backoffPollInterval(
        latest?.some(isRolloutPolling) ? ROLLOUT_POLL_INTERVAL_MS : false,
        q,
      );
    },
  });

export function useRolloutMutations() {
  const invalidate = [platformKeys.rollouts()];
  const create = useApiMutation({
    mutationFn: (body: components["schemas"]["CreateRuntimeRolloutRequest"]) =>
      api.runtimes.createRollout({ body }),
    invalidate: [...invalidate, platformKeys.runtimes()],
    toastError: false,
  });
  const action = useApiMutation({
    mutationFn: (v: { id: string; action: "pause" | "resume" | "cancel" }) => {
      const path = { rollout: v.id };
      if (v.action === "pause") return api.runtimes.pauseRollout({ path });
      if (v.action === "resume") return api.runtimes.resumeRollout({ path });
      return api.runtimes.cancelRollout({ path });
    },
    invalidate,
  });
  const promote = useApiMutation({
    mutationFn: (v: { id: string; canary_percent: number }) =>
      api.runtimes.promoteRollout({
        path: { rollout: v.id },
        body: { canary_percent: v.canary_percent },
      }),
    invalidate,
    toastError: false,
  });
  const rollback = useApiMutation({
    mutationFn: (v: { id: string; reason?: string }) =>
      api.runtimes.rollbackRollout({
        path: { rollout: v.id },
        body: v.reason ? { reason: v.reason } : {},
      }),
    invalidate: [...invalidate, platformKeys.runtimes()],
    toastError: false,
  });
  return { create, action, promote, rollback };
}

export function useRestoreTenant() {
  const queryClient = useQueryClient();
  return useApiMutation({
    mutationFn: (tenant: components["schemas"]["Tenant"]) =>
      api.tenants.restore({ path: { tenant: tenant.id } }),
    invalidate: [platformKeys.tenants(), platformKeys.overviewAll(), meKeys.me()],
    onSuccess: (_, tenant) =>
      queryClient.invalidateQueries({ queryKey: tenantKeys.detail(tenant.slug) }),
  });
}
