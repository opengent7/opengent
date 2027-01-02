import { collect, type components } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { meKeys } from "~/features/auth/api";
import { tenantKeys } from "~/features/tenants/api";

export type ModelVirtualKey = components["schemas"]["ModelVirtualKey"];
export type ModelVirtualKeyList = components["schemas"]["ModelVirtualKeyList"];
export type CreatedModelVirtualKey = components["schemas"]["CreatedModelVirtualKey"];
export type ModelGatewayEndpoints = components["schemas"]["ModelGatewayEndpoints"];
export type ModelKeyModel = components["schemas"]["ModelKeyModel"];
export type InstanceState = components["schemas"]["Instance"]["state"];

export const BINDABLE_INSTANCE_STATES: readonly InstanceState[] = [
  "pending",
  "provisioning",
  "starting",
  "running",
  "hibernating",
  "hibernated",
  "waking",
  "restarting",
  "stopping",
  "stopped",
  "reclaiming",
  "failed",
  "unavailable",
  "snapshotting",
  "rebuilding",
];

const PAGE_SIZE = 50;

export const modelKeyKeys = {
  mineAll: (user: string, tenant: string) => [...meKeys.all, user, "model-keys", tenant] as const,
  mine: (user: string, tenant: string, cursor?: string) =>
    [...modelKeyKeys.mineAll(user, tenant), cursor ?? ""] as const,
  mineModels: (user: string, tenant: string, projectId: string) =>
    [...meKeys.all, user, "model-key-models", tenant, projectId] as const,
  mineInstances: (user: string, tenant: string, projectId: string) =>
    [...meKeys.all, user, "model-key-instances", tenant, projectId] as const,
  tenantAll: (tenant: string) => [...tenantKeys.all(tenant), "model-virtual-keys"] as const,
  tenant: (tenant: string, projectId?: string, cursor?: string, userId?: string) =>
    [...modelKeyKeys.tenantAll(tenant), projectId ?? "", userId ?? "", cursor ?? ""] as const,
};

export const myModelKeysQuery = (user: string, tenant: string, cursor?: string) =>
  queryOptions({
    queryKey: modelKeyKeys.mine(user, tenant, cursor),
    queryFn: ({ signal }) =>
      api.modelVirtualKeys.listMyModelKeys({
        query: { page_size: PAGE_SIZE, page_token: cursor },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousPage(modelKeyKeys.mineAll(user, tenant)),
  });

export const myModelKeyModelsQuery = (tenant: string, projectId: string, user = "") =>
  queryOptions({
    queryKey: modelKeyKeys.mineModels(user, tenant, projectId),
    queryFn: ({ signal }) =>
      api.modelVirtualKeys.listMyModelKeyModels({
        query: { project_id: projectId },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
    staleTime: 30_000,
  });

export const myProjectInstancesQuery = (tenant: string, projectId: string, user = "") =>
  queryOptions({
    queryKey: modelKeyKeys.mineInstances(user, tenant, projectId),
    queryFn: async ({ signal }) => ({
      items: await collect((page_token) =>
        api.instances.list({
          query: {
            scope: "mine",
            project_id: projectId,
            state: [...BINDABLE_INSTANCE_STATES],
            page_size: 200,
            page_token,
          },
          headers: { "X-OpenGent-Tenant": tenant },
          signal,
        }),
      ),
    }),
    staleTime: 30_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const tenantModelKeysQuery = (
  tenant: string,
  projectId?: string,
  cursor?: string,
  userId?: string,
) =>
  queryOptions({
    queryKey: modelKeyKeys.tenant(tenant, projectId, cursor, userId),
    queryFn: ({ signal }) =>
      api.modelVirtualKeys.list({
        query: {
          page_size: PAGE_SIZE,
          page_token: cursor,
          project_id: projectId,
          user_id: userId,
        },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
  });
