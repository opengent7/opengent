import { collect } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";

export const tenantKeys = {
  root: ["tenant"] as const,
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

export const platformTenantSearchQuery = (q: string) =>
  queryOptions({
    queryKey: ["platform", "tenants", "switcher", q] as const,
    queryFn: () => api.tenants.list({ query: { page_size: 20, ...(q ? { q } : {}) } }),
    staleTime: 60_000,
  });
