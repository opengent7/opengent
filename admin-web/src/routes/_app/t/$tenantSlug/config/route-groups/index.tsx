import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { RouteGroupsPage } from "~/features/model-gateway/components/RouteGroupsPage";
import { ROUTE_GROUPS_VIEWS } from "~/features/model-gateway/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/route-groups/")({
  validateSearch: z.object({
    view: z.enum(ROUTE_GROUPS_VIEWS).catch("groups").default("groups"),
    cursor: z.string().optional(),
    q: z.string().optional(),
  }),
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
