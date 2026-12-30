import { createFileRoute } from "@tanstack/react-router";

import { PlatformProjectsPage } from "~/features/platform/components/PlatformProjectsPage";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const PROJECT_STATUSES = ["active", "archived"] as const;

export const Route = createFileRoute("/_app/platform/projects")({
  validateSearch: defineSearchSchema((raw) => ({
    q: parseOptionalString(raw.q),
    tenant: parseOptionalString(raw.tenant),
    status: parseEnum(PROJECT_STATUSES, raw.status),
    cursor: parseOptionalString(raw.cursor),
  })),
  component: () => <PlatformProjectsPage search={Route.useSearch()} />,
});
