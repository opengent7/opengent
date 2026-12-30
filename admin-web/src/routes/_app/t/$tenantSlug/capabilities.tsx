import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { CapabilitiesPage } from "~/features/capabilities/components/CapabilitiesPage";
import { CAPABILITY_TABS } from "~/features/capabilities/search";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

const OAUTH_RESULTS = ["ok", "error"] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/capabilities")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(CAPABILITY_TABS, raw.tab, "skills"),
    oauth: parseEnum(OAUTH_RESULTS, raw.oauth),
  })),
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
