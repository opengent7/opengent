import { collect, type components, OpenGentApiError } from "@opengent/sdk";
import { keepPreviousData, queryOptions, useQueryClient } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";
import { meKeys } from "~/features/auth/api";
import { useApiMutation } from "~/hooks/useApiMutation";

/** 平台区（超级管理员）的 query key：不属于任何租户，以 platform 开头。 */
export const platformKeys = {
  all: ["platform"] as const,
  tenants: () => [...platformKeys.all, "tenants"] as const,
  tenantPage: (cursor?: string) => [...platformKeys.tenants(), "page", cursor ?? ""] as const,
  allTenants: () => [...platformKeys.tenants(), "all"] as const,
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

/** 全部租户（概览统计与筛选器）。 */
export const allTenantsQuery = () =>
  queryOptions({
    queryKey: platformKeys.allTenants(),
    queryFn: () =>
      collect((page_token) => api.tenants.list({ query: { page_size: 200, page_token } })),
    staleTime: 30_000,
  });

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
