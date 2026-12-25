import { createFileRoute, stripSearchParams, useNavigate } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { can } from "~/features/access/permissions";
import { auditQuery, mcpProxyAuditQuery } from "~/features/audit/api";
import { AuditPage } from "~/features/audit/components/AuditPage";
import { RANGES } from "~/features/audit/range";
import { serviceAccountsQuery } from "~/features/service-accounts/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/audit")({
  validateSearch: z.object({
    tab: z.enum(["logs", "mcp_proxy"]).optional().catch(undefined),
    range: z.enum(RANGES).catch("7d").default("7d"),
    actor: z.string().optional(),
    action: z.string().optional(),
    resource_type: z.string().optional(),
    result: z.enum(["success", "failure"]).optional().catch(undefined),
    cursor: z.string().optional(),
    mcp_status: z
      .enum(["ok", "denied", "upstream_error", "failed", "aborted"])
      .optional()
      .catch(undefined),
    mcp_server_id: z.string().optional(),
    mcp_cursor: z.string().optional(),
  }),
  search: { middlewares: [stripSearchParams({ range: "7d" as const })] },
  beforeLoad: requireCan("audit.view"),
  loaderDeps: ({ search }) => ({ search }),
  loader: ({ context, params, deps }) => {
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
