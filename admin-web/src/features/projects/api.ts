import { queryOptions, useQuery } from "@tanstack/react-query";

import { api } from "~/api/client";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { tenantKeys } from "~/features/tenants/api";

export const projectKeys = {
  list: (tenant: string) => tenantKeys.projects(tenant),
  detail: (tenant: string, project: string) => [...tenantKeys.projects(tenant), project] as const,
  members: (tenant: string, project: string) =>
    [...projectKeys.detail(tenant, project), "members"] as const,
  llmBudget: (tenant: string, project: string) =>
    [...projectKeys.detail(tenant, project), "llmBudget"] as const,
};

export const projectLlmBudgetQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: projectKeys.llmBudget(tenant, project),
    queryFn: ({ signal }) =>
      api.projects.getLlmBudget({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project },
        signal,
      }),
  });

export const projectQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: projectKeys.detail(tenant, project),
    queryFn: ({ signal }) =>
      api.projects.get({ headers: { "X-OpenGent-Tenant": tenant }, path: { project }, signal }),
  });

export const projectMembersQuery = (tenant: string, project: string, cursor?: string, q?: string) =>
  queryOptions({
    queryKey: [...projectKeys.members(tenant, project), "page", cursor ?? "", q ?? ""] as const,
    queryFn: ({ signal }) =>
      api.projects.listMembers({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project },
        query: {
          page_size: 50,
          ...(cursor ? { page_token: cursor } : {}),
          ...(q ? { q } : {}),
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousPage(projectKeys.members(tenant, project)),
  });

export const projectMemberSearchQuery = (tenant: string, project: string, q: string) =>
  queryOptions({
    queryKey: [...projectKeys.members(tenant, project), "search", q] as const,
    queryFn: ({ signal }) =>
      api.projects.listMembers({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project },
        query: { page_size: 20, ...(q ? { q } : {}) },
        signal,
      }),
    enabled: Boolean(tenant) && Boolean(project),
    staleTime: 30_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const tenantMemberSearchQuery = (tenant: string, q: string) =>
  queryOptions({
    queryKey: [...tenantKeys.all(tenant), "members", "search", q] as const,
    queryFn: ({ signal }) =>
      api.members.listTenant({
        path: { tenant },
        query: { page_size: 20, ...(q ? { q } : {}) },
        signal,
      }),
    staleTime: 30_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const projectMembersByIdsQuery = (
  tenant: string,
  project: string,
  ids: readonly string[],
) => {
  const unique = [...new Set(ids.filter(Boolean))].sort();
  return queryOptions({
    queryKey: [...projectKeys.members(tenant, project), "byId", unique] as const,
    queryFn: ({ signal }) =>
      api.projects.listMembers({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project },
        query: { user_id: unique, page_size: Math.max(unique.length, 1) },
        signal,
      }),
    enabled: Boolean(tenant) && Boolean(project) && unique.length > 0,
    staleTime: 30_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });
};

const MEMBERS_BY_ID_BATCH = 200;

const membersByIdQuery = (tenant: string, ids: readonly (string | undefined | null)[]) => {
  const unique = [...new Set(ids.filter((id): id is string => Boolean(id)))].sort();
  return queryOptions({
    queryKey: [...tenantKeys.all(tenant), "members", "byId", unique] as const,
    queryFn: async ({ signal }) => {
      const batches: string[][] = [];
      for (let i = 0; i < unique.length; i += MEMBERS_BY_ID_BATCH) {
        batches.push(unique.slice(i, i + MEMBERS_BY_ID_BATCH));
      }
      const pages = await Promise.all(
        batches.map((user_id) =>
          api.members.listTenant({
            path: { tenant },
            query: { user_id, page_size: MEMBERS_BY_ID_BATCH },
            signal,
          }),
        ),
      );
      return pages.flatMap((p) => p.items);
    },
    enabled: Boolean(tenant) && unique.length > 0,
    staleTime: 60_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
  });
};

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
