import { createFileRoute, stripSearchParams, useNavigate } from "@tanstack/react-router";
import { z } from "zod";

import { AuditPage } from "~/features/audit/components/AuditPage";
import { RANGES } from "~/features/audit/range";

export const Route = createFileRoute("/_app/platform/audit")({
  validateSearch: z.object({
    range: z.enum(RANGES).catch("7d").default("7d"),
    tenant: z.string().optional(),
    actor: z.string().optional(),
    action: z.string().optional(),
    resource_type: z.string().optional(),
    result: z.enum(["success", "failure"]).optional().catch(undefined),
    cursor: z.string().optional(),
  }),
  search: { middlewares: [stripSearchParams({ range: "7d" as const })] },
  component: PlatformAuditRoute,
});

function PlatformAuditRoute() {
  const navigate = useNavigate({ from: Route.fullPath });
  return (
    <AuditPage
      search={Route.useSearch()}
      onSearch={(search) => void navigate({ search, replace: true })}
    />
  );
}
