import { collect } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export const dashboardKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "dashboard"] as const,
  instances: (tenant: string) => [...dashboardKeys.all(tenant), "instances"] as const,
  usage: (tenant: string, timeZone: string) =>
    [...dashboardKeys.all(tenant), "usage", "daily", timeZone] as const,
};

export const dashboardInstancesQuery = (tenant: string) =>
  queryOptions({
    queryKey: dashboardKeys.instances(tenant),
    queryFn: () =>
      collect((page_token) =>
        api.instances.list({ query: { scope: "tenant", page_size: 200, page_token } }),
      ),
    refetchInterval: 30_000,
  });

export const dashboardUsageQuery = (tenant: string, timeZone: string) =>
  queryOptions({
    queryKey: dashboardKeys.usage(tenant, timeZone),
    queryFn: () => api.usage.getDaily({ query: { days: 7, tz: timeZone } }),
  });
