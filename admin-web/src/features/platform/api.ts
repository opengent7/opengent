import { collect, type components, OpenGentApiError } from "@opengent/sdk";
import { keepPreviousData, queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";
import { meKeys } from "~/features/auth/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export type PlatformTrendDays = 7 | 30;

export const platformKeys = {
  all: ["platform"] as const,
  overview: (tz: string, days: PlatformTrendDays) =>
    [...platformKeys.all, "overview", { tz, days }] as const,
  tenants: () => [...platformKeys.all, "tenants"] as const,
  tenantPage: (cursor?: string) => [...platformKeys.tenants(), "page", cursor ?? ""] as const,
  suspendedTenants: () => [...platformKeys.tenants(), "suspended"] as const,
  plans: () => [...platformKeys.all, "plans"] as const,
  poolGrants: () => [...platformKeys.all, "pool-grants"] as const,
  projects: (f: object) => [...platformKeys.all, "projects", f] as const,
  users: (f: object) => [...platformKeys.all, "users", f] as const,
  rollouts: () => [...platformKeys.all, "runtime-rollouts"] as const,
  runtimes: () => [...platformKeys.all, "runtimes"] as const,
  runtimeRegistrationSettings: () =>
    [...platformKeys.all, "runtime-registration-settings"] as const,
  agentPackageSettings: () => [...platformKeys.all, "agent-package-settings"] as const,
  providerPolicy: () => [...platformKeys.all, "provider-policy"] as const,
  settings: () => [...platformKeys.all, "settings"] as const,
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
  providers: () => ["catalog", "providers"] as const,
};

export const tenantPageQuery = (cursor?: string) =>
  queryOptions({
    queryKey: platformKeys.tenantPage(cursor),
    queryFn: () => api.tenants.list({ query: { page_size: 50, page_token: cursor } }),
    placeholderData: keepPreviousData,
  });

/** 只读聚合接口，不触发跨租户列表审计。 */
export const platformOverviewQuery = (tz: string, days: PlatformTrendDays = 7) =>
  queryOptions({
    queryKey: platformKeys.overview(tz, days),
    queryFn: () => api.platform.getOverview({ query: { days, tz } }),
    refetchInterval: 30_000,
    placeholderData: keepPreviousData,
  });

export const suspendedTenantsQuery = () =>
  queryOptions({
    queryKey: platformKeys.suspendedTenants(),
    queryFn: () =>
      api.tenants.list({ query: { page_size: 20, status: "suspended", include_total: true } }),
    staleTime: 30_000,
  });

const TENANTS_BY_ID_BATCH = 200;

const tenantsByIdQuery = (ids: readonly (string | undefined | null)[]) => {
  const unique = [...new Set(ids.filter((id): id is string => Boolean(id)))].sort();
  return queryOptions({
    queryKey: [...platformKeys.tenants(), "byId", unique] as const,
    queryFn: async () => {
      const batches: string[][] = [];
      for (let i = 0; i < unique.length; i += TENANTS_BY_ID_BATCH) {
        batches.push(unique.slice(i, i + TENANTS_BY_ID_BATCH));
      }
      const pages = await Promise.all(
        batches.map((id) => api.tenants.list({ query: { id, page_size: TENANTS_BY_ID_BATCH } })),
      );
      return pages.flatMap((p) => p.items);
    },
    enabled: unique.length > 0,
    staleTime: 60_000,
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
  queryOptions({ queryKey: platformKeys.plans(), queryFn: () => api.plans.list() });

export const poolGrantsQuery = () =>
  queryOptions({ queryKey: platformKeys.poolGrants(), queryFn: () => api.poolGrants.list() });

export const imageBuildSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.imageBuild(),
    queryFn: () => api.platform.getImageBuildSettings(),
  });

export const platformGatewayPluginsQuery = () =>
  queryOptions({
    queryKey: platformKeys.modelGatewayPlugins(),
    queryFn: () => api.modelGatewayPlugins.listPlatform(),
  });

export const runtimesQuery = () =>
  queryOptions({
    queryKey: platformKeys.runtimes(),
    queryFn: () => api.runtimes.list(),
    refetchInterval: 15_000,
  });

export const runtimeRegistrationSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.runtimeRegistrationSettings(),
    queryFn: () => api.platform.getRuntimeRegistrationSettings(),
  });

export const agentPackageSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.agentPackageSettings(),
    queryFn: () => api.platform.getAgentPackageSettings(),
  });

export const platformProviderPolicyQuery = () =>
  queryOptions({
    queryKey: platformKeys.providerPolicy(),
    queryFn: () => api.platform.getProviderPolicy(),
  });

export const providerDefinitionsQuery = () =>
  queryOptions({
    queryKey: catalogKeys.providers(),
    queryFn: () => api.providers.listDefinitions(),
    staleTime: 60_000,
  });

export const signupRequestsQuery = (
  status?: components["schemas"]["SignupRequestRecord"]["status"],
  cursor?: string,
) =>
  queryOptions({
    queryKey: [...platformKeys.signupRequests(), { status, cursor }],
    queryFn: () =>
      api.platform.listSignupRequests({ query: { status, page_size: 50, page_token: cursor } }),
  });

export const runtimeVerificationsQuery = (version: string) =>
  queryOptions({
    queryKey: platformKeys.verifications(version),
    queryFn: ({ signal }) =>
      collect((page_token) =>
        api.runtimes.listVerifications({
          path: { runtime_version: version },
          query: { page_size: 100, page_token },
          signal,
        }),
      ),
    refetchInterval: 15_000,
  });

export const verificationProjectsQuery = (tenantId: string) =>
  queryOptions({
    queryKey: [...platformKeys.all, "verification", "projects", tenantId],
    queryFn: ({ signal }) =>
      collect((page_token) =>
        api.platform.listProjects({
          query: { tenant_id: tenantId, page_size: 200, page_token },
          signal,
        }),
      ),
    enabled: Boolean(tenantId),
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

export const agentsQuery = () =>
  queryOptions({ queryKey: catalogKeys.agents(), queryFn: () => api.agents.list() });

type AgentVersion = components["schemas"]["AgentVersion"];

export function artifactsInProgress(items: AgentVersion[] | undefined): boolean {
  return (items ?? []).some((v) =>
    (v.artifacts ?? []).some((a) => a.status === "pending" || a.status === "fetching"),
  );
}

export const agentVersionsQuery = (agent: string) =>
  queryOptions({
    queryKey: catalogKeys.versions(agent),
    queryFn: () => api.agents.listVersions({ path: { agent } }),
    refetchInterval: (query) =>
      artifactsInProgress(query.state.data?.items as AgentVersion[] | undefined) ? 5_000 : false,
  });

/** tar.gz 经底层 openapi-fetch 以 application/gzip 原样发送（SDK 方法仅发 JSON）。 */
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
    queryFn: () => api.platform.getSystemSettings(),
  });

export const rolloutsQuery = () =>
  queryOptions({
    queryKey: platformKeys.rollouts(),
    queryFn: ({ signal }) =>
      collect((page_token) =>
        api.runtimes.listRollouts({ query: { page_size: 200, page_token }, signal }),
      ),
    refetchInterval: 15_000,
  });

export function useRolloutMutations() {
  const invalidate = [platformKeys.rollouts()];
  const create = useApiMutation({
    mutationFn: (body: components["schemas"]["CreateRuntimeRolloutRequest"]) =>
      api.runtimes.createRollout({ body }),
    invalidate: [...invalidate, platformKeys.runtimes()],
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
  });
  return { create, action, promote };
}

export function useRestoreTenant() {
  const queryClient = useQueryClient();
  return useApiMutation({
    mutationFn: (tenant: components["schemas"]["Tenant"]) =>
      api.tenants.restore({ path: { tenant: tenant.id } }),
    invalidate: [platformKeys.tenants(), meKeys.me()],
    onSuccess: (_, tenant) =>
      queryClient.invalidateQueries({ queryKey: tenantKeys.detail(tenant.slug) }),
  });
}
