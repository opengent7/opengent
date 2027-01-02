import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { type AuditRange, sinceOf } from "~/features/audit/range";
import type { McpProxyStatusFilter } from "~/features/capabilities/api";
import { platformKeys } from "~/features/platform/api";
import { tenantKeys } from "~/features/tenants/api";

export type AuditTab = "logs" | "mcp_proxy";

export type AuditSearch = {
  tab?: AuditTab;
  range: AuditRange;
  tenant?: string;
  actor?: string;
  action?: string;
  resource_type?: string;
  result?: "success" | "failure";
  cursor?: string;
  mcp_status?: McpProxyStatusFilter;
  mcp_server_id?: string;
  mcp_cursor?: string;
};

export const auditKeys = {
  all: (tenant: string | undefined) =>
    [...(tenant ? tenantKeys.all(tenant) : platformKeys.all), "audit"] as const,
  list: (tenant: string | undefined, search: AuditSearch) => [
    ...auditKeys.all(tenant),
    {
      range: search.range,
      tenant: tenant ? undefined : search.tenant,
      actor: search.actor,
      action: search.action || undefined,
      resource_type: search.resource_type || undefined,
      result: search.result,
      cursor: search.cursor,
    },
  ],
  recent: (tenant: string, limit: number, range: AuditRange = "7d") =>
    [...auditKeys.all(tenant), "recent", range, limit] as const,
  mcpProxy: (
    tenant: string,
    opts?: { status?: McpProxyStatusFilter; mcpServerId?: string; pageToken?: string },
  ) =>
    [
      ...auditKeys.all(tenant),
      "mcp-proxy",
      opts?.status ?? "",
      opts?.mcpServerId ?? "",
      opts?.pageToken ?? "",
    ] as const,
};

export const mcpProxyAuditQuery = (
  tenant: string,
  opts?: {
    status?: McpProxyStatusFilter;
    mcpServerId?: string;
    pageToken?: string;
    pageSize?: number;
  },
) =>
  queryOptions({
    queryKey: auditKeys.mcpProxy(tenant, opts),
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
    queryFn: ({ signal }) =>
      api.mcpServers.listMcpProxyRequests({
        headers: { "X-OpenGent-Tenant": tenant },
        query: {
          status: opts?.status,
          mcp_server_id: opts?.mcpServerId,
          page_token: opts?.pageToken,
          page_size: opts?.pageSize ?? 50,
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const dashboardAuditQuery = (tenant: string, limit = 6, range: AuditRange = "7d") =>
  queryOptions({
    queryKey: auditKeys.recent(tenant, limit, range),
    queryFn: ({ signal }) =>
      api.auditLogs.list({
        query: {
          page_size: limit,
          since: sinceOf(range),
        },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

const auditPageSince = new WeakMap<object, string | undefined>();

export function getAuditPageSince(page: object | undefined): string | undefined {
  return page ? auditPageSince.get(page) : undefined;
}

export const auditQuery = (tenant: string | undefined, search: AuditSearch) =>
  queryOptions({
    queryKey: auditKeys.list(tenant, search),
    queryFn: async ({ signal }) => {
      const since = sinceOf(search.range);
      const filter = {
        page_size: 50,
        page_token: search.cursor,
        since,
        actor_id: search.actor,
        action: search.action || undefined,
        resource_type: search.resource_type || undefined,
        result: search.result,
      };
      const res = tenant
        ? await api.auditLogs.list({
            query: filter,
            headers: { "X-OpenGent-Tenant": tenant },
            signal,
          })
        : await api.auditLogs.listPlatform({
            query: { ...filter, tenant_id: search.tenant },
            signal,
          });
      auditPageSince.set(res, since);
      return res;
    },
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: tenant
      ? keepPreviousPage(tenantKeys.all(tenant))
      : (previous, query) => {
          const prior = query?.queryKey[2] as { tenant?: string } | undefined;
          return query?.queryKey[0] === "platform" && prior?.tenant === search.tenant
            ? previous
            : undefined;
        },
  });
