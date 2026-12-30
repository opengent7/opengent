import { createFileRoute, stripSearchParams, useNavigate } from "@tanstack/react-router";

import { AuditPage } from "~/features/audit/components/AuditPage";
import { RANGES } from "~/features/audit/range";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const AUDIT_RESULTS = ["success", "failure"] as const;

export const Route = createFileRoute("/_app/platform/audit")({
  validateSearch: defineSearchSchema((raw) => ({
    range: parseEnum(RANGES, raw.range, "7d"),
    tenant: parseOptionalString(raw.tenant),
    actor: parseOptionalString(raw.actor),
    action: parseOptionalString(raw.action),
    resource_type: parseOptionalString(raw.resource_type),
    result: parseEnum(AUDIT_RESULTS, raw.result),
    cursor: parseOptionalString(raw.cursor),
  })),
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
