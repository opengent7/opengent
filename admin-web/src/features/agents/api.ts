import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export { agentVersionsQuery, agentsQuery, catalogKeys as agentKeys } from "~/features/platform/api";

/** 租户的 Agent 启用与固定版本（M6 A1）：key 以租户开头，切换租户不串用缓存。 */
export const tenantAgentKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "tenant-agents"] as const,
};

export const tenantAgentsQuery = (tenant: string) =>
  queryOptions({
    queryKey: tenantAgentKeys.all(tenant),
    queryFn: () => api.agents.listTenant(),
  });
