import { keepPreviousData, queryOptions, useQuery } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

/** 项目列表沿用 tenantKeys.projects（壳层计算权限时已加载）；详情与成员挂在其下，失效列表时一并失效。 */
export const projectKeys = {
  list: (tenant: string) => tenantKeys.projects(tenant),
  detail: (tenant: string, project: string) => [...tenantKeys.projects(tenant), project] as const,
  members: (tenant: string, project: string) =>
    [...projectKeys.detail(tenant, project), "members"] as const,
};

export const projectQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: projectKeys.detail(tenant, project),
    queryFn: () => api.projects.get({ path: { project } }),
  });

export const projectMembersQuery = (tenant: string, project: string, cursor?: string) =>
  queryOptions({
    queryKey: [...projectKeys.members(tenant, project), "page", cursor ?? ""] as const,
    queryFn: () =>
      api.projects.listMembers({
        path: { project },
        query: { page_size: 50, ...(cursor ? { page_token: cursor } : {}) },
      }),
    placeholderData: keepPreviousData,
  });

/** 选择项目成员时按邮箱或姓名在服务端搜索（前 20 个），不拉取项目的全部成员。 */
export const projectMemberSearchQuery = (tenant: string, project: string, q: string) =>
  queryOptions({
    queryKey: [...projectKeys.members(tenant, project), "search", q] as const,
    queryFn: () =>
      api.projects.listMembers({
        path: { project },
        query: { page_size: 20, ...(q ? { q } : {}) },
      }),
    enabled: Boolean(tenant) && Boolean(project),
    staleTime: 30_000,
  });

export const tenantMemberSearchQuery = (tenant: string, q: string) =>
  queryOptions({
    queryKey: [...tenantKeys.all(tenant), "members", "search", q] as const,
    queryFn: () =>
      api.members.listTenant({
        path: { tenant },
        query: { page_size: 20, ...(q ? { q } : {}) },
      }),
    staleTime: 30_000,
  });

/** 按候选成员 ID 批量检查哪些用户已是该项目成员，避免分页成员列表漏排除其他页已有成员。 */
export const projectMembersByIdsQuery = (
  tenant: string,
  project: string,
  ids: readonly string[],
) => {
  const unique = [...new Set(ids.filter(Boolean))].sort();
  return queryOptions({
    queryKey: [...projectKeys.members(tenant, project), "byId", unique] as const,
    queryFn: () =>
      api.projects.listMembers({
        path: { project },
        query: { user_id: unique, page_size: Math.max(unique.length, 1) },
      }),
    enabled: Boolean(tenant) && Boolean(project) && unique.length > 0,
    staleTime: 30_000,
  });
};

/** 单次按 ID 查询的成员数上限（与接口的 user_id maxItems、page_size 上限一致）。 */
const MEMBERS_BY_ID_BATCH = 200;

/** 按 ID 读取成员（把列表中的成员 ID 显示为姓名），只请求页面上出现的成员，不拉取全部成员。 */
export const membersByIdQuery = (tenant: string, ids: readonly (string | undefined | null)[]) => {
  const unique = [...new Set(ids.filter((id): id is string => Boolean(id)))].sort();
  return queryOptions({
    queryKey: [...tenantKeys.all(tenant), "members", "byId", unique] as const,
    queryFn: async () => {
      const batches: string[][] = [];
      for (let i = 0; i < unique.length; i += MEMBERS_BY_ID_BATCH) {
        batches.push(unique.slice(i, i + MEMBERS_BY_ID_BATCH));
      }
      const pages = await Promise.all(
        batches.map((user_id) =>
          api.members.listTenant({
            path: { tenant },
            query: { user_id, page_size: MEMBERS_BY_ID_BATCH },
          }),
        ),
      );
      return pages.flatMap((p) => p.items);
    },
    enabled: Boolean(tenant) && unique.length > 0,
    staleTime: 60_000,
    placeholderData: keepPreviousData,
  });
};

/** 成员 ID → 显示名（姓名或邮箱）；未加载或已不是成员时返回 fallback（默认为 ID 本身）。 */
export function useMemberNames(tenant: string, ids: readonly (string | undefined | null)[]) {
  const query = useQuery(membersByIdQuery(tenant, ids));
  const byId = new Map((query.data ?? []).map((m) => [m.user_id, m]));
  return {
    query,
    member: (id: string | undefined | null) => (id ? byId.get(id) : undefined),
    name: (id: string | undefined | null, fallback?: string) => {
      const m = id ? byId.get(id) : undefined;
      return m ? m.name || m.email : (fallback ?? id ?? "");
    },
  };
}
