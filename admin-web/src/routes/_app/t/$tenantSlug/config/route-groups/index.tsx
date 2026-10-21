import { createFileRoute } from "@tanstack/react-router";

import { RouteGroupsPage } from "~/features/model-gateway/components/RouteGroupsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/route-groups/")({
  component: RouteGroupsRoute,
});

function RouteGroupsRoute() {
  return <RouteGroupsPage tenant={Route.useParams().tenantSlug} />;
}
