import { collect } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";

/** 租户作用域的 query key 一律以租户开头，切换租户后不串用缓存（AGENTS.md §4.5）。 */
export const tenantKeys = {
  all: (tenant: string) => ["tenant", tenant] as const,
  detail: (tenant: string) => [...tenantKeys.all(tenant), "detail"] as const,
  projects: (tenant: string) => [...tenantKeys.all(tenant), "projects"] as const,
};

export const tenantQuery = (slug: string) =>
  queryOptions({
    queryKey: tenantKeys.detail(slug),
    queryFn: () => api.tenants.get({ path: { tenant: slug } }),
    staleTime: 60_000,
  });

/** 调用者可见的全部项目（含 my_role）。租户头显式传入，不依赖当前租户的全局设置。 */
export const tenantProjectsQuery = (slug: string) =>
  queryOptions({
    queryKey: tenantKeys.projects(slug),
    queryFn: () =>
      collect((page_token) =>
        api.projects.list({
          query: { page_size: 200, page_token },
          headers: { "X-OpenGent-Tenant": slug },
        }),
      ),
    staleTime: 60_000,
  });

/** 超级管理员租户切换器的服务端搜索（按名称或标识，前 20 个；完整列表在平台区的租户管理中）。 */
export const platformTenantSearchQuery = (q: string) =>
  queryOptions({
    queryKey: ["platform", "tenants", "switcher", q] as const,
    queryFn: () => api.tenants.list({ query: { page_size: 20, ...(q ? { q } : {}) } }),
    staleTime: 60_000,
  });
