import { collect } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";

export const tenantKeys = {
  root: ["tenant"] as const,
  all: (tenant: string) => ["tenant", tenant] as const,
  detail: (tenant: string) => [...tenantKeys.all(tenant), "detail"] as const,
  projects: (tenant: string) => [...tenantKeys.all(tenant), "projects"] as const,
  activeProjectWithMemberProbe: (tenant: string) =>
    [...tenantKeys.projects(tenant), "probe", "active-with-member"] as const,
};

export const tenantQuery = (slug: string) =>
  queryOptions({
    queryKey: tenantKeys.detail(slug),
    queryFn: ({ signal }) => api.tenants.get({ path: { tenant: slug }, signal }),
    staleTime: 60_000,
  });

export const tenantProjectsQuery = (slug: string) =>
  queryOptions({
    queryKey: tenantKeys.projects(slug),
    queryFn: ({ signal }) =>
      collect((page_token) =>
        api.projects.list({
          query: { page_size: 200, page_token },
          headers: { "X-OpenGent-Tenant": slug },
          signal,
        }),
      ),
    staleTime: 60_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const tenantHasActiveProjectWithMemberQuery = (slug: string) =>
  queryOptions({
    queryKey: tenantKeys.activeProjectWithMemberProbe(slug),
    queryFn: async ({ signal }) => {
      let page_token: string | undefined;
      let pageSize = 20;
      const seenTokens = new Set<string>();
      for (;;) {
        if (signal?.aborted) {
          throw signal.reason ?? new DOMException("The operation was aborted.", "AbortError");
        }
        const page = await api.projects.list({
          query: { page_size: pageSize, ...(page_token ? { page_token } : {}) },
          headers: { "X-OpenGent-Tenant": slug },
          signal,
        });
        if (page.items.some((p) => p.status === "active" && p.member_count > 0)) {
          return true;
        }
        if (
          !page.next_page_token ||
          page.items.length === 0 ||
          seenTokens.has(page.next_page_token)
        ) {
          return false;
        }
        seenTokens.add(page.next_page_token);
        page_token = page.next_page_token;
        pageSize = 200;
      }
    },
    staleTime: 60_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const platformTenantSearchQuery = (q: string) =>
  queryOptions({
    queryKey: ["platform", "tenants", "switcher", q] as const,
    queryFn: ({ signal }) =>
      api.tenants.list({ query: { page_size: 20, ...(q ? { q } : {}) }, signal }),
    staleTime: 60_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });
