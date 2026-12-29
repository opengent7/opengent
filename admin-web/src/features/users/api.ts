import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { getSessionEpoch } from "~/features/auth/session";
import { seedMemberNameCache } from "~/features/projects/api";
import { tenantKeys } from "~/features/tenants/api";

export const userKeys = {
  members: (tenant: string) => [...tenantKeys.all(tenant), "members"] as const,
  memberPage: (tenant: string, cursor: string | undefined, q?: string, pageSize = 50) =>
    [
      ...userKeys.members(tenant),
      "page",
      cursor ?? "",
      q ?? "",
      ...(pageSize !== 50 ? [pageSize] : []),
    ] as const,
  allMembers: (tenant: string) => [...userKeys.members(tenant), "all"] as const,
  invitations: (tenant: string) => [...tenantKeys.all(tenant), "invitations"] as const,
};

export const membersPageQuery = (
  tenant: string,
  cursor: string | undefined,
  q?: string,
  pageSize = 50,
) =>
  queryOptions({
    queryKey: userKeys.memberPage(tenant, cursor, q, pageSize),
    queryFn: async ({ client, signal }) => {
      const epoch = getSessionEpoch();
      const res = await api.members.listTenant({
        path: { tenant },
        query: { page_size: pageSize, page_token: cursor, ...(q ? { q } : {}) },
        signal,
      });
      if (getSessionEpoch() === epoch) {
        seedMemberNameCache(tenant, res.items, client);
      }
      return res;
    },
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
  });

export const invitationsQuery = (tenant: string) =>
  queryOptions({
    queryKey: userKeys.invitations(tenant),
    queryFn: ({ signal }) => api.members.listInvitations({ path: { tenant }, signal }),
  });
