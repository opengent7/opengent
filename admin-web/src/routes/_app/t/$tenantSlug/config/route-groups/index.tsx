import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { RouteGroupsPage } from "~/features/model-gateway/components/RouteGroupsPage";
import { ROUTE_GROUPS_VIEWS } from "~/features/model-gateway/search";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/route-groups/")({
  validateSearch: defineSearchSchema((raw) => ({
    view: parseEnum(ROUTE_GROUPS_VIEWS, raw.view, "groups"),
    cursor: parseOptionalString(raw.cursor),
    q: parseOptionalString(raw.q),
  })),
  search: { middlewares: [stripSearchParams({ view: "groups" as const })] },
  component: RouteGroupsRoute,
});

function RouteGroupsRoute() {
  const { tenantSlug } = Route.useParams();
  const { view, cursor, q } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <RouteGroupsPage
      tenant={tenantSlug}
      view={view}
      cursor={cursor}
      q={q}
      onQueryChange={(nextQ) =>
        void navigate({ search: { view, cursor: undefined, q: nextQ }, replace: true })
      }
      onViewChange={(next) => void navigate({ search: { view: next, q }, replace: true })}
    />
  );
}
