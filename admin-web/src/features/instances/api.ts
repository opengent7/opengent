import { infiniteQueryOptions, keepPreviousData, queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { isTransitional } from "~/features/instances/actions";
import { tenantKeys } from "~/features/tenants/api";

export type InstanceFilters = {
  project?: string;
  state?: string[];
  owner?: string;
  target?: string;
  q?: string;
  cursor?: string;
};

export const instanceKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "instances"] as const,
  list: (tenant: string, f: InstanceFilters) => [...instanceKeys.all(tenant), "list", f] as const,
  detail: (tenant: string, id: string) => [...instanceKeys.all(tenant), "detail", id] as const,
};

/** 有实例处于过渡状态时每 3 秒刷新，直到稳定。 */
const pollWhileTransitional = (states: string[]) =>
  states.some((s) => isTransitional(s as never)) ? 3000 : false;

export const instancesQuery = (tenant: string, f: InstanceFilters) =>
  queryOptions({
    queryKey: instanceKeys.list(tenant, f),
    queryFn: () =>
      api.instances.list({
        query: {
          scope: "tenant",
          page_size: 50,
          page_token: f.cursor,
          project_id: f.project,
          state: f.state as never,
          owner_id: f.owner,
          target_id: f.target,
          q: f.q || undefined,
        },
      }),
    placeholderData: keepPreviousData,
    refetchInterval: (q) => pollWhileTransitional((q.state.data?.items ?? []).map((i) => i.state)),
  });

/** 实例的快照（最新的在前）；有快照在创建或删除中时每 3 秒刷新。 */
export const instanceSnapshotsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "snapshots"] as const,
    queryFn: () => api.snapshots.listInstance({ path: { instance: id }, query: { page_size: 50 } }),
    refetchInterval: (q) =>
      (q.state.data?.items ?? []).some((s) =>
        ["pending", "uploading", "deleting"].includes(s.status),
      )
        ? 3000
        : false,
  });

export const instanceQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: instanceKeys.detail(tenant, id),
    queryFn: () => api.instances.get({ path: { instance: id } }),
    refetchInterval: (q) => pollWhileTransitional(q.state.data ? [q.state.data.state] : []),
  });

/** Readable runtime catalog scoped to the current tenant cache. */
export const instanceRuntimesQuery = (tenantId: string) =>
  queryOptions({
    queryKey: [...tenantKeys.all(tenantId), "instances", "runtimes"] as const,
    queryFn: ({ signal }) => api.runtimes.list({ signal }),
  });

/** 实例的操作记录（最新的在前，游标分页）；实例处于过渡状态时每 3 秒刷新。 */
export const instanceOperationsQuery = (tenant: string, id: string, transitional: boolean) =>
  infiniteQueryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "operations"] as const,
    queryFn: ({ pageParam }) =>
      api.instances.listOperations({
        path: { instance: id },
        query: { page_size: 20, page_token: pageParam },
      }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_page_token,
    refetchInterval: transitional ? 3000 : false,
  });

/** 实例的事件（保留 24 小时，最新的在前）：只取状态变化与警告，操作进度见操作记录。 */
export const instanceEventsQuery = (tenant: string, id: string, transitional: boolean) =>
  infiniteQueryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "events"] as const,
    queryFn: ({ pageParam }) =>
      api.instances.listEvents({
        path: { instance: id },
        query: {
          type: ["instance.updated", "instance.warning"],
          page_size: 20,
          page_token: pageParam,
        },
      }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_page_token,
    refetchInterval: transitional ? 3000 : false,
  });

/** 运行中实例的 Runtime 系统日志（最近 tail 行，只含系统日志）；读取写审计，所以只在用户请求时加载。 */
export const instanceLogsQuery = (tenant: string, id: string, tail: number) =>
  queryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "logs", tail] as const,
    queryFn: () => api.instances.getLogs({ path: { instance: id }, query: { tail } }),
    staleTime: Infinity,
    gcTime: 0,
  });
