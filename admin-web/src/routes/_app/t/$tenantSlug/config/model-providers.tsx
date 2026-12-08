import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { ProvidersPage } from "~/features/config/components/ProvidersPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-providers")({
  validateSearch: z.object({
    tab: z.enum(["providers", "secrets"]).catch("providers").default("providers"),
  }),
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
  return <ProvidersPage tenant={Route.useParams().tenantSlug} tab={Route.useSearch().tab} />;
}
