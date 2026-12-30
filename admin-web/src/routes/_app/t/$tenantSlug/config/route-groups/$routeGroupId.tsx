import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { RouteGroupDetailPage } from "~/features/model-gateway/components/RouteGroupDetailPage";
import { ROUTE_GROUP_TABS } from "~/features/model-gateway/search";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/route-groups/$routeGroupId")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(ROUTE_GROUP_TABS, raw.tab, "members"),
  })),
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
