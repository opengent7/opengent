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
};

export const dashboardInstanceStatsQuery = (tenant: string) =>
  queryOptions({
    queryKey: dashboardKeys.instanceStats(tenant),
    queryFn: ({ signal }) => api.instances.getStats({ signal }),
    refetchInterval: 30_000,
  });

export const dashboardUsageQuery = (tenant: string, timeZone: string, days: TrendDays = 7) =>
  queryOptions({
    queryKey: dashboardKeys.usage(tenant, timeZone, days),
    queryFn: ({ signal }) => api.usage.getDaily({ query: { days, tz: timeZone }, signal }),
  });

export const dashboardOperationsQuery = (tenant: string, actorType?: "user" | "system") =>
  queryOptions({
    queryKey: dashboardKeys.operations(tenant, actorType),
    queryFn: ({ signal }) =>
      api.operations.list({ query: { page_size: 6, actor_type: actorType }, signal }),
    refetchInterval: (q) =>
      q.state.data?.items.some((o) => o.status === "pending" || o.status === "running")
        ? 5_000
        : 30_000,
  });

export const dashboardSystemStatusQuery = (tenant: string) =>
  queryOptions({
    queryKey: dashboardKeys.systemStatus(tenant),
    queryFn: ({ signal }) => api.system.getStatus({ signal }),
    refetchInterval: 30_000,
  });
