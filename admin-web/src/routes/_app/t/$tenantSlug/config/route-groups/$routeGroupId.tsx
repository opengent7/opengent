import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { RouteGroupDetailPage } from "~/features/model-gateway/components/RouteGroupDetailPage";
import { ROUTE_GROUP_TABS } from "~/features/model-gateway/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/route-groups/$routeGroupId")({
  validateSearch: z.object({
    tab: z.enum(ROUTE_GROUP_TABS).catch("members").default("members"),
  }),
  search: { middlewares: [stripSearchParams({ tab: "members" as const })] },
  component: RouteGroupRoute,
});

function RouteGroupRoute() {
  const { tenantSlug, routeGroupId } = Route.useParams();
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <RouteGroupDetailPage
      tenant={tenantSlug}
      routeGroupId={routeGroupId}
      tab={tab}
      onTabChange={(next) => void navigate({ search: { tab: next }, replace: true })}
    />
  );
}
