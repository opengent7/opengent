import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export type TrendDays = 7 | 30;
export const PENDING_COUNT_STALE_MS = 60_000;

export const dashboardKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "dashboard"] as const,
  instanceStats: (tenant: string) => [...dashboardKeys.all(tenant), "instance-stats"] as const,
  usage: (tenant: string, timeZone: string, days: TrendDays = 7) =>
    [...dashboardKeys.all(tenant), "usage", "daily", timeZone, days] as const,
  operations: (tenant: string, actorType?: "user" | "system") =>
    [...dashboardKeys.all(tenant), "operations", actorType ?? "all"] as const,
  systemStatus: (tenant: string) => [...dashboardKeys.all(tenant), "system-status"] as const,
  pendingProviderRequests: (tenant: string) =>
    [...dashboardKeys.all(tenant), "pending-provider-requests"] as const,
};

export const dashboardInstanceStatsQuery = (tenant: string) =>
  queryOptions({
    queryKey: dashboardKeys.instanceStats(tenant),
    queryFn: () => api.instances.getStats(),
    refetchInterval: 30_000,
  });

export const dashboardUsageQuery = (tenant: string, timeZone: string, days: TrendDays = 7) =>
  queryOptions({
    queryKey: dashboardKeys.usage(tenant, timeZone, days),
    queryFn: () => api.usage.getDaily({ query: { days, tz: timeZone } }),
  });

export const dashboardOperationsQuery = (tenant: string, actorType?: "user" | "system") =>
  queryOptions({
    queryKey: dashboardKeys.operations(tenant, actorType),
    queryFn: () => api.operations.list({ query: { page_size: 6, actor_type: actorType } }),
    refetchInterval: (q) =>
      q.state.data?.items.some((o) => o.status === "pending" || o.status === "running")
        ? 5_000
        : 30_000,
  });

export const dashboardSystemStatusQuery = (tenant: string) =>
  queryOptions({
    queryKey: dashboardKeys.systemStatus(tenant),
    queryFn: () => api.system.getStatus(),
    refetchInterval: 30_000,
  });

export const dashboardPendingProviderRequestsCountQuery = (tenant: string) =>
  queryOptions({
    queryKey: dashboardKeys.pendingProviderRequests(tenant),
    queryFn: () =>
      api.providers.listRequests({
        query: { status: "pending", page_size: 1, include_total: true },
      }),
    select: (data) => data.total ?? data.items.length,
    staleTime: PENDING_COUNT_STALE_MS,
  });
