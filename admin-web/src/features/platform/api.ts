import { collect, type components, OpenGentApiError } from "@opengent/sdk";
import { keepPreviousData, queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";
import { meKeys } from "~/features/auth/api";
import { useApiMutation } from "~/hooks/useApiMutation";

/** 平台概览趋势范围。 */
export type PlatformTrendDays = 7 | 30;

/** 平台区（超级管理员）的 query key：不属于任何租户，以 platform 开头。 */
export const platformKeys = {
  all: ["platform"] as const,
  overview: (tz: string, days: PlatformTrendDays) =>
    [...platformKeys.all, "overview", { tz, days }] as const,
  tenants: () => [...platformKeys.all, "tenants"] as const,
  tenantPage: (cursor?: string) => [...platformKeys.tenants(), "page", cursor ?? ""] as const,
  tenantOverview: () => [...platformKeys.tenants(), "overview"] as const,
  suspendedTenants: () => [...platformKeys.tenants(), "suspended"] as const,
  plans: () => [...platformKeys.all, "plans"] as const,
  poolGrants: () => [...platformKeys.all, "pool-grants"] as const,
  projects: (f: object) => [...platformKeys.all, "projects", f] as const,
  users: (f: object) => [...platformKeys.all, "users", f] as const,
  rollouts: () => [...platformKeys.all, "runtime-rollouts"] as const,
  runtimes: () => [...platformKeys.all, "runtimes"] as const,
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
};

export const tenantPageQuery = (cursor?: string) =>
  queryOptions({
    queryKey: platformKeys.tenantPage(cursor),
    queryFn: () => api.tenants.list({ query: { page_size: 50, page_token: cursor } }),
    placeholderData: keepPreviousData,
  });

/** 超级管理员平台概览：跨租户聚合统计、每日趋势、租户排行与底层组件状态（只读聚合，不写跨租户列表审计）。 */
export const platformOverviewQuery = (tz: string, days: PlatformTrendDays = 7) =>
  queryOptions({
    queryKey: platformKeys.overview(tz, days),
    queryFn: () => api.platform.getOverview({ query: { days, tz } }),
    refetchInterval: 30_000,
    placeholderData: keepPreviousData,
  });

/** 已暂停租户列表（前 20 个），用于在平台概览告警中列出具体暂停租户名称。 */
export const suspendedTenantsQuery = () =>
  queryOptions({
    queryKey: platformKeys.suspendedTenants(),
    queryFn: () =>
      api.tenants.list({ query: { page_size: 20, status: "suspended", include_total: true } }),
    staleTime: 30_000,
  });

/** 平台概览的租户统计：总数、启用数与停用中的租户（前 20 个），不拉取全部租户。 */
export const tenantOverviewQuery = () =>
  queryOptions({
    queryKey: platformKeys.tenantOverview(),
    queryFn: async () => {
      const [all, active, suspended] = await Promise.all([
        api.tenants.list({ query: { page_size: 1, include_total: true } }),
        api.tenants.list({ query: { page_size: 1, status: "active", include_total: true } }),
        api.tenants.list({ query: { page_size: 20, status: "suspended", include_total: true } }),
      ]);
      return {
        total: all.total ?? 0,
        active: active.total ?? 0,
        suspended: suspended.items,
        suspendedTotal: suspended.total ?? suspended.items.length,
      };
    },
    staleTime: 30_000,
  });

/** 单次按 ID 查询的租户数上限（与接口的 id maxItems、page_size 上限一致）。 */
const TENANTS_BY_ID_BATCH = 200;

/** 按 ID 读取租户（把列表中的租户 ID 显示为名称），只请求页面上出现的租户。 */
export const tenantsByIdQuery = (ids: readonly (string | undefined | null)[]) => {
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

/** 租户 ID → 名称；未加载或已删除时返回 fallback（默认为 ID 本身）。 */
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

/** 平台资源池的分配（机器 → 租户或套餐，需求文档 §6.8.7）。 */
export const poolGrantsQuery = () =>
  queryOptions({ queryKey: platformKeys.poolGrants(), queryFn: () => api.poolGrants.list() });

/** 自定义镜像构建的平台设置（plan-custom-images.md 4.5、6.1）。 */
export const imageBuildSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.imageBuild(),
    queryFn: () => api.platform.getImageBuildSettings(),
  });

/** 平台的模型网关插件目录（manifest、摘要、兼容性与平台允许 / 禁止）。 */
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

/** 验证实例所有者的候选：按邮箱或姓名在服务端搜索平台用户（前 20 个），再由调用方筛出所选租户的成员。 */
export const verificationUsersQuery = (q: string) =>
  queryOptions({
    queryKey: platformKeys.users({ verification: true, q }),
    queryFn: ({ signal }) =>
      api.platform.listUsers({ query: { page_size: 20, ...(q ? { q } : {}) }, signal }),
  });

export const agentsQuery = () =>
  queryOptions({ queryKey: catalogKeys.agents(), queryFn: () => api.agents.list() });

type AgentVersion = components["schemas"]["AgentVersion"];

/** 有制品在等待或正在拉取时每 5 秒刷新一次版本列表（拉取在后台任务中进行）。 */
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

/**
 * 上传制品：tar.gz 以 application/gzip 原样发送（SDK 的资源方法只发 JSON，这里用底层 openapi-fetch 客户端，认证照常注入）。
 */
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
