import type { components } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { keepPreviousPage } from "~/api/queryClient";
import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export { agentVersionsQuery, agentsQuery, catalogKeys as agentKeys } from "~/features/platform/api";

export type ProviderRequestStatusFilter = components["schemas"]["ProviderRequestStatus"] | "all";

export const tenantAgentKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "tenant-agents"] as const,
};

export const tenantAgentsQuery = (tenant: string) =>
  queryOptions({
    queryKey: tenantAgentKeys.all(tenant),
    queryFn: ({ signal }) =>
      api.agents.listTenant({ headers: { "X-OpenGent-Tenant": tenant }, signal }),
  });

export const tenantProviderKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "tenant-providers"] as const,
};

export const tenantProvidersQuery = (tenant: string) =>
  queryOptions({
    queryKey: tenantProviderKeys.all(tenant),
    queryFn: ({ signal }) =>
      api.providers.listTenant({ headers: { "X-OpenGent-Tenant": tenant }, signal }),
  });

export const tenantT3PolicyKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "t3-policy"] as const,
};

export const tenantT3PolicyQuery = (tenant: string) =>
  queryOptions({
    queryKey: tenantT3PolicyKeys.all(tenant),
    queryFn: ({ signal }) =>
      api.agents.getTenantT3Policy({ headers: { "X-OpenGent-Tenant": tenant }, signal }),
  });

export const providerRequestKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "provider-requests"] as const,
  list: (
    tenant: string,
    filter: { status?: components["schemas"]["ProviderRequestStatus"]; project_id?: string },
    cursor?: string,
    includeTotal?: boolean,
  ) =>
    [
      ...providerRequestKeys.all(tenant),
      "list",
      filter,
      cursor ?? "",
      Boolean(includeTotal),
    ] as const,
};

export const providerRequestsQuery = (
  tenant: string,
  status?: components["schemas"]["ProviderRequestStatus"],
  opts?: { project_id?: string; cursor?: string; include_total?: boolean },
) => {
  const filter = {
    ...(status ? { status } : {}),
    ...(opts?.project_id ? { project_id: opts.project_id } : {}),
  };
  return queryOptions({
    queryKey: providerRequestKeys.list(tenant, filter, opts?.cursor, opts?.include_total),
    queryFn: ({ signal }) =>
      api.providers.listRequests({
        headers: { "X-OpenGent-Tenant": tenant },
        query: {
          ...filter,
          page_size: 50,
          ...(opts?.cursor ? { page_token: opts.cursor } : {}),
          ...(opts?.include_total ? { include_total: true } : {}),
        },
        signal,
      }),
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
  });
};

export const providerRequestsPendingCountQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...providerRequestKeys.all(tenant), "pending-count"] as const,
    queryFn: ({ signal }) =>
      api.providers.listRequests({
        headers: { "X-OpenGent-Tenant": tenant },
        query: { status: "pending", page_size: 1, include_total: true },
        signal,
      }),
    select: (data) => data.total ?? data.items.length,
    staleTime: 60_000,
  });
