import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export const dashboardKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "dashboard"] as const,
  instanceStats: (tenant: string) => [...dashboardKeys.all(tenant), "instance-stats"] as const,
  usage: (tenant: string, timeZone: string) =>
    [...dashboardKeys.all(tenant), "usage", "daily", timeZone] as const,
};

/** 全租户实例按状态的计数（服务端聚合，不再拉取全部实例）。 */
export const dashboardInstanceStatsQuery = (tenant: string) =>
  queryOptions({
    queryKey: dashboardKeys.instanceStats(tenant),
    queryFn: () => api.instances.getStats(),
    refetchInterval: 30_000,
  });

export const dashboardUsageQuery = (tenant: string, timeZone: string) =>
  queryOptions({
    queryKey: dashboardKeys.usage(tenant, timeZone),
    queryFn: () => api.usage.getDaily({ query: { days: 7, tz: timeZone } }),
  });
