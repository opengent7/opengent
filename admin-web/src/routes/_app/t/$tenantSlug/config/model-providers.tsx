import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { ProvidersPage } from "~/features/config/components/ProvidersPage";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

const PROVIDER_TABS = ["providers", "secrets"] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-providers")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(PROVIDER_TABS, raw.tab, "providers"),
  })),
  search: { middlewares: [stripSearchParams({ tab: "providers" as const })] },
  beforeLoad: (args) => {
    requireCan("config.view")(args);
    if (args.search.tab === "secrets") {
      throw redirect({
        to: "/t/$tenantSlug/config/secrets",
        params: { tenantSlug: args.params.tenantSlug },
        replace: true,
      });
    }
  },
  component: ProvidersRoute,
});

function ProvidersRoute() {
  return <ProvidersPage tenant={Route.useParams().tenantSlug} />;
}
