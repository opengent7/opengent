import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export const operationKeys = {
  detail: (tenant: string, operation: string) =>
    [...tenantKeys.all(tenant), "operations", operation] as const,
};

export const operationQuery = (tenant: string, operation: string) =>
  queryOptions({
    queryKey: operationKeys.detail(tenant, operation),
    queryFn: ({ signal }) =>
      api.instances.getOperation({
        path: { operation },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
    refetchInterval: (query) =>
      query.state.data && ["pending", "running"].includes(query.state.data.status) ? 1500 : false,
  });
