import { collect } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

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

export const projectMembersQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: projectKeys.members(tenant, project),
    queryFn: () => api.projects.listMembers({ path: { project } }),
  });

/** 添加项目成员时按邮箱或姓名在服务端搜索租户成员（前 20 个）。 */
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

/** 租户的全部有效成员（按 ID 显示成员名称）。 */
export const allTenantMembersQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...tenantKeys.all(tenant), "members", "all"] as const,
    queryFn: () =>
      collect((page_token) =>
        api.members.listTenant({ path: { tenant }, query: { page_size: 200, page_token } }),
      ),
    staleTime: 60_000,
  });
