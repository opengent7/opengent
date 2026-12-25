import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import type { OperationActorTypeFilter, OperationStatusFilter } from "~/features/operations/search";
import { tenantKeys } from "~/features/tenants/api";

export type OperationListFilters = {
  status?: OperationStatusFilter;
  project?: string;
  actor_type?: OperationActorTypeFilter;
};

export const operationKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "operations"] as const,
  lists: (tenant: string) => [...operationKeys.all(tenant), "list"] as const,
  list: (tenant: string, filters: OperationListFilters = {}, cursor?: string) =>
    [...operationKeys.lists(tenant), filters, cursor ?? ""] as const,
  detail: (tenant: string, operation: string) => [...operationKeys.all(tenant), operation] as const,
};

export const operationsListQuery = (
  tenant: string,
  filters: OperationListFilters = {},
  cursor?: string,
) =>
  queryOptions({
    queryKey: operationKeys.list(tenant, filters, cursor),
    queryFn: ({ signal }) =>
      api.operations.list({
        headers: { "X-OpenGent-Tenant": tenant },
        query: {
          page_size: 50,
          ...(filters.status ? { status: filters.status } : {}),
          ...(filters.project ? { project_id: filters.project } : {}),
          ...(filters.actor_type ? { actor_type: filters.actor_type } : {}),
          ...(cursor ? { page_token: cursor } : {}),
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
    refetchInterval: (query) =>
      backoffPollInterval(
        query.state.data?.items.some((op) => ["pending", "running"].includes(op.status))
          ? 5_000
          : false,
        query,
      ),
  });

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
      backoffPollInterval(
        query.state.data && ["pending", "running"].includes(query.state.data.status) ? 1500 : false,
        query,
      ),
  });
