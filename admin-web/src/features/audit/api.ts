import { keepPreviousData, queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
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
  list: (tenant: string | undefined, search: AuditSearch, since: string | undefined) => [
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
      since,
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
    queryFn: () =>
      api.mcpServers.listMcpProxyRequests({
        headers: { "X-OpenGent-Tenant": tenant },
        query: {
          status: opts?.status,
          mcp_server_id: opts?.mcpServerId,
          page_token: opts?.pageToken,
          page_size: opts?.pageSize ?? 50,
        },
      }),
  });

export const auditQuery = (tenant: string | undefined, search: AuditSearch) => {
  const since = sinceOf(search.range);
  return queryOptions({
    queryKey: auditKeys.list(tenant, search, since?.slice(0, 16)),
    queryFn: () => {
      const filter = {
        page_size: 50,
        page_token: search.cursor,
        since,
        actor_id: search.actor,
        action: search.action || undefined,
        resource_type: search.resource_type || undefined,
        result: search.result,
      };
      return tenant
        ? api.auditLogs.list({ query: filter, headers: { "X-OpenGent-Tenant": tenant } })
        : api.auditLogs.listPlatform({ query: { ...filter, tenant_id: search.tenant } });
    },
    placeholderData: keepPreviousData,
  });
};
