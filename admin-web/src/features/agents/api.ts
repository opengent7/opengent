import type { components } from "@opengent/sdk";
import { keepPreviousData, queryOptions } from "@tanstack/react-query";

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
    queryFn: () => api.agents.listTenant(),
  });

export const tenantProviderKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "tenant-providers"] as const,
};

export const tenantProvidersQuery = (tenant: string) =>
  queryOptions({
    queryKey: tenantProviderKeys.all(tenant),
    queryFn: () => api.providers.listTenant(),
  });

export const providerRequestKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "provider-requests"] as const,
  list: (
    tenant: string,
    filter: { status?: components["schemas"]["ProviderRequestStatus"]; project_id?: string },
    cursor?: string,
  ) => [...providerRequestKeys.all(tenant), "list", filter, cursor ?? ""] as const,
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
    queryKey: providerRequestKeys.list(tenant, filter, opts?.cursor),
    queryFn: () =>
      api.providers.listRequests({
        query: {
          ...filter,
          page_size: 50,
          ...(opts?.cursor ? { page_token: opts.cursor } : {}),
          ...(opts?.include_total ? { include_total: true } : {}),
        },
      }),
    placeholderData: keepPreviousData,
  });
};

export const providerRequestsPendingCountQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...providerRequestKeys.all(tenant), "pending-count"] as const,
    queryFn: () =>
      api.providers.listRequests({
        query: { status: "pending", page_size: 1, include_total: true },
      }),
    select: (data) => data.total ?? data.items.length,
    staleTime: 60_000,
  });

export const agentPackagePolicyKey = (tenant: string) =>
  [...tenantKeys.all(tenant), "agent-package-policy"] as const;

export const agentPackagePolicyQuery = (tenant: string) =>
  queryOptions({
    queryKey: agentPackagePolicyKey(tenant),
    queryFn: () => api.agents.getTenantPackagePolicy(),
  });
