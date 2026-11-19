import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { RouteGroupsPage } from "~/features/model-gateway/components/RouteGroupsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/route-groups/")({
  validateSearch: z.object({ cursor: z.string().optional() }),
  component: RouteGroupsRoute,
});

function RouteGroupsRoute() {
  return (
    <RouteGroupsPage tenant={Route.useParams().tenantSlug} cursor={Route.useSearch().cursor} />
  );
}
