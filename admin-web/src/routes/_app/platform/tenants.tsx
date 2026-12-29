import { createFileRoute } from "@tanstack/react-router";

import { TenantsPage } from "~/features/platform/components/TenantsPage";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const TENANT_STATUSES = ["active", "suspended", "deleting"] as const;

export const Route = createFileRoute("/_app/platform/tenants")({
  validateSearch: defineSearchSchema((raw) => ({
    q: parseOptionalString(raw.q),
    status: parseEnum(TENANT_STATUSES, raw.status),
    plan: parseOptionalString(raw.plan),
    cursor: parseOptionalString(raw.cursor),
  })),
  component: () => <TenantsPage search={Route.useSearch()} />,
});
