import { keepPreviousData, queryOptions } from "@tanstack/react-query";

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

export const instanceQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: instanceKeys.detail(tenant, id),
    queryFn: () => api.instances.get({ path: { instance: id } }),
    refetchInterval: (q) => pollWhileTransitional(q.state.data ? [q.state.data.state] : []),
  });
