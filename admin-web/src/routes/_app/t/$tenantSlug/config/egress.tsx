import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { EgressPage } from "~/features/config/components/EgressPage";
import { EGRESS_TABS } from "~/features/config/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/egress")({
  validateSearch: z.object({
    tab: z.enum(EGRESS_TABS).catch("rules").default("rules"),
    status: z.enum(["pending", "approved", "rejected"]).catch("pending").default("pending"),
    instance: z.string().optional(),
    host: z.string().optional(),
    since: z.string().optional(),
    until: z.string().optional(),
    cursor: z.string().optional(),
  }),
  search: {
    middlewares: [stripSearchParams({ tab: "rules" as const, status: "pending" as const })],
  },
  beforeLoad: requireCan("config.view"),
  component: EgressRoute,
});

function EgressRoute() {
  return <EgressPage tenant={Route.useParams().tenantSlug} search={Route.useSearch()} />;
}
