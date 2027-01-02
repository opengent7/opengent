import { createFileRoute, stripSearchParams, useNavigate } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { can } from "~/features/access/permissions";
import { auditQuery, mcpProxyAuditQuery } from "~/features/audit/api";
import { AuditPage } from "~/features/audit/components/AuditPage";
import { RANGES } from "~/features/audit/range";
import { serviceAccountsQuery } from "~/features/service-accounts/api";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const AUDIT_TABS = ["logs", "mcp_proxy"] as const;
const AUDIT_RESULTS = ["success", "failure"] as const;
const MCP_STATUSES = ["ok", "denied", "upstream_error", "failed", "aborted"] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/audit")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(AUDIT_TABS, raw.tab),
    range: parseEnum(RANGES, raw.range, "7d"),
    actor: parseOptionalString(raw.actor),
    action: parseOptionalString(raw.action),
    resource_type: parseOptionalString(raw.resource_type),
    result: parseEnum(AUDIT_RESULTS, raw.result),
    cursor: parseOptionalString(raw.cursor),
    mcp_status: parseEnum(MCP_STATUSES, raw.mcp_status),
    mcp_server_id: parseOptionalString(raw.mcp_server_id),
    mcp_cursor: parseOptionalString(raw.mcp_cursor),
  })),
  search: { middlewares: [stripSearchParams({ range: "7d" as const })] },
  beforeLoad: requireCan("audit.view"),
  preloadStaleTime: 0,
  loaderDeps: ({ search }) => ({ search }),
  loader: ({ context, params, deps, preload }) => {
    if (preload) return;
    const { queryClient, access } = context;
    const { tenantSlug } = params;
    const { search } = deps;
    if (search.tab === "mcp_proxy") {
      void queryClient.prefetchQuery(
        mcpProxyAuditQuery(tenantSlug, {
          status: search.mcp_status,
          mcpServerId: search.mcp_server_id,
          pageToken: search.mcp_cursor,
        }),
      );
    } else {
      void queryClient.prefetchQuery(auditQuery(tenantSlug, search));
      if (can(access, "service_accounts.view")) {
        void queryClient.prefetchQuery(serviceAccountsQuery(tenantSlug));
      }
    }
  },
  component: AuditRoute,
});

function AuditRoute() {
  const navigate = useNavigate({ from: Route.fullPath });
  return (
    <AuditPage
      tenant={Route.useParams().tenantSlug}
      search={Route.useSearch()}
      onSearch={(search) => void navigate({ search, replace: true })}
    />
  );
}
