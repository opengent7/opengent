import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { EgressPage } from "~/features/config/components/EgressPage";
import { EGRESS_TABS } from "~/features/config/search";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const EGRESS_STATUSES = ["pending", "approved", "rejected"] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/config/egress")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(EGRESS_TABS, raw.tab, "rules"),
    status: parseEnum(EGRESS_STATUSES, raw.status, "pending"),
    instance: parseOptionalString(raw.instance),
    host: parseOptionalString(raw.host),
    since: parseOptionalString(raw.since),
    until: parseOptionalString(raw.until),
    cursor: parseOptionalString(raw.cursor),
  })),
  search: {
    middlewares: [stripSearchParams({ tab: "rules" as const, status: "pending" as const })],
  },
  beforeLoad: requireCan("config.view"),
  component: EgressRoute,
});

function EgressRoute() {
  return <EgressPage tenant={Route.useParams().tenantSlug} search={Route.useSearch()} />;
}
