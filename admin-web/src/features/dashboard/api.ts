import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { tenantKeys } from "~/features/tenants/api";

export type TrendDays = 7 | 30;
export const PENDING_COUNT_STALE_MS = 60_000;

export const dashboardKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "dashboard"] as const,
  instanceStats: (tenant: string) => [...dashboardKeys.all(tenant), "instance-stats"] as const,
  usage: (tenant: string, timeZone: string, days: TrendDays = 7) =>
    [...dashboardKeys.all(tenant), "usage", "daily", timeZone, days] as const,
  operationsAll: (tenant: string) => [...dashboardKeys.all(tenant), "operations"] as const,
  operations: (tenant: string, actorType?: "user" | "system") =>
    [...dashboardKeys.operationsAll(tenant), actorType ?? "all"] as const,
  systemStatus: (tenant: string) => [...dashboardKeys.all(tenant), "system-status"] as const,
};

const tenantHeaders = (tenant: string) => ({ "X-OpenGent-Tenant": tenant });

export const dashboardInstanceStatsQuery = (tenant: string) =>
  queryOptions({
    queryKey: dashboardKeys.instanceStats(tenant),
    queryFn: ({ signal }) => api.instances.getStats({ headers: tenantHeaders(tenant), signal }),
    refetchInterval: (q) => backoffPollInterval(30_000, q),
  });

export const dashboardUsageQuery = (tenant: string, timeZone: string, days: TrendDays = 7) =>
  queryOptions({
    queryKey: dashboardKeys.usage(tenant, timeZone, days),
    queryFn: ({ signal }) =>
      api.usage.getDaily({ query: { days, tz: timeZone }, headers: tenantHeaders(tenant), signal }),
  });

export const dashboardOperationsQuery = (tenant: string, actorType?: "user" | "system") =>
  queryOptions({
    queryKey: dashboardKeys.operations(tenant, actorType),
    queryFn: ({ signal }) =>
      api.operations.list({
        query: { page_size: 6, actor_type: actorType },
        headers: tenantHeaders(tenant),
        signal,
      }),
    refetchInterval: (q) =>
      backoffPollInterval(
        q.state.data?.items.some((o) => o.status === "pending" || o.status === "running")
          ? 5_000
          : 30_000,
        q,
      ),
  });

export const dashboardSystemStatusQuery = (tenant: string) =>
  queryOptions({
    queryKey: dashboardKeys.systemStatus(tenant),
    queryFn: ({ signal }) => api.system.getStatus({ headers: tenantHeaders(tenant), signal }),
    refetchInterval: (q) => backoffPollInterval(30_000, q),
  });
