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
  list: (tenant: string | undefined, search: AuditSearch) => [
    ...(tenant ? tenantKeys.all(tenant) : platformKeys.all),
    "audit",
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
  mcpProxy: (
    tenant: string,
    opts?: { status?: McpProxyStatusFilter; mcpServerId?: string; pageToken?: string },
  ) =>
    [
      ...tenantKeys.all(tenant),
      "audit",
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

export const auditQuery = (tenant: string | undefined, search: AuditSearch) =>
  queryOptions({
    queryKey: auditKeys.list(tenant, search),
    queryFn: ({ signal }) => {
      const filter = {
        page_size: 50,
        page_token: search.cursor,
        since: sinceOf(search.range),
        actor_id: search.actor,
        action: search.action || undefined,
        resource_type: search.resource_type || undefined,
        result: search.result,
      };
      return tenant
        ? api.auditLogs.list({ query: filter, headers: { "X-OpenGent-Tenant": tenant }, signal })
        : api.auditLogs.listPlatform({ query: { ...filter, tenant_id: search.tenant }, signal });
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
