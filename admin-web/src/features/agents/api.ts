import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export { agentVersionsQuery, agentsQuery, catalogKeys as agentKeys } from "~/features/platform/api";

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

export const agentPackagePolicyKey = (tenant: string) =>
  [...tenantKeys.all(tenant), "agent-package-policy"] as const;

export const agentPackagePolicyQuery = (tenant: string) =>
  queryOptions({
    queryKey: agentPackagePolicyKey(tenant),
    queryFn: () => api.agents.getTenantPackagePolicy(),
  });
