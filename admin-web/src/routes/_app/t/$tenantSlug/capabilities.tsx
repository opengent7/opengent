import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { CapabilitiesPage } from "~/features/capabilities/components/CapabilitiesPage";
import { CAPABILITY_TABS } from "~/features/capabilities/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/capabilities")({
  validateSearch: z.object({
    tab: z.enum(CAPABILITY_TABS).catch("skills").default("skills"),
    oauth: z.enum(["ok", "error"]).optional().catch(undefined),
  }),
  search: { middlewares: [stripSearchParams({ tab: "skills" as const })] },
  beforeLoad: requireCan("capabilities.view"),
  component: CapabilitiesRoute,
});

function CapabilitiesRoute() {
  const search = Route.useSearch();
  return (
    <CapabilitiesPage
      tenant={Route.useParams().tenantSlug}
      tab={search.tab}
      oauthResult={search.oauth}
    />
  );
}
