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

export const instanceRuntimesQuery = (tenantId: string) =>
  queryOptions({
    queryKey: [...tenantKeys.all(tenantId), "instances", "runtimes"] as const,
    queryFn: ({ signal }) => api.runtimes.list({ signal }),
  });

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

/** 读取会写审计日志，调用方须仅在用户主动请求时启用查询。 */
export const instanceLogsQuery = (tenant: string, id: string, tail: number) =>
  queryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "logs", tail] as const,
    queryFn: () => api.instances.getLogs({ path: { instance: id }, query: { tail } }),
    staleTime: Infinity,
    gcTime: 0,
  });

export const instanceCapabilitiesQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "capabilities"] as const,
    queryFn: () =>
      api.capabilities.listInstance({
        path: { instance: id },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
  });
