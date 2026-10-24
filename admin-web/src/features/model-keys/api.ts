import type { components } from "@opengent/sdk";
import { keepPreviousData, queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { meKeys } from "~/features/auth/api";
import { tenantKeys } from "~/features/tenants/api";

export type ModelVirtualKey = components["schemas"]["ModelVirtualKey"];
export type ModelVirtualKeyList = components["schemas"]["ModelVirtualKeyList"];
export type CreatedModelVirtualKey = components["schemas"]["CreatedModelVirtualKey"];
export type ModelGatewayEndpoints = components["schemas"]["ModelGatewayEndpoints"];

const PAGE_SIZE = 50;

/**
 * 模型网关虚拟 Key（P1）。本人的 Key 属于登录用户与所选租户（键以 me + 用户开头，再带租户）；租户管理员的列表属于租户
 * （以 tenantKeys 开头，切换租户后不串用缓存）。
 */
export const modelKeyKeys = {
  mineAll: (user: string, tenant: string) => [...meKeys.all, user, "model-keys", tenant] as const,
  mine: (user: string, tenant: string, cursor?: string) =>
    [...modelKeyKeys.mineAll(user, tenant), cursor ?? ""] as const,
  tenantAll: (tenant: string) => [...tenantKeys.all(tenant), "model-virtual-keys"] as const,
  tenant: (tenant: string, projectId?: string, cursor?: string) =>
    [...modelKeyKeys.tenantAll(tenant), projectId ?? "", cursor ?? ""] as const,
};

export const myModelKeysQuery = (user: string, tenant: string, cursor?: string) =>
  queryOptions({
    queryKey: modelKeyKeys.mine(user, tenant, cursor),
    queryFn: () =>
      api.modelVirtualKeys.listMyModelKeys({
        query: { page_size: PAGE_SIZE, page_token: cursor },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    placeholderData: keepPreviousData,
  });

export const tenantModelKeysQuery = (tenant: string, projectId?: string, cursor?: string) =>
  queryOptions({
    queryKey: modelKeyKeys.tenant(tenant, projectId, cursor),
    queryFn: () =>
      api.modelVirtualKeys.list({
        query: { page_size: PAGE_SIZE, page_token: cursor, project_id: projectId },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    placeholderData: keepPreviousData,
  });
