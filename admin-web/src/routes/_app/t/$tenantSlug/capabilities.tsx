import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import {
  CAPABILITY_TABS,
  CapabilitiesPage,
} from "~/features/capabilities/components/CapabilitiesPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/capabilities")({
  validateSearch: z.object({ tab: z.enum(CAPABILITY_TABS).catch("skills").default("skills") }),
  search: { middlewares: [stripSearchParams({ tab: "skills" as const })] },
  beforeLoad: requireCan("capabilities.view"),
  component: CapabilitiesRoute,
});

function CapabilitiesRoute() {
  return <CapabilitiesPage tenant={Route.useParams().tenantSlug} tab={Route.useSearch().tab} />;
}
