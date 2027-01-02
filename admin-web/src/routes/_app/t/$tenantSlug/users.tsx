import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { invitationsQuery, membersPageQuery } from "~/features/users/api";
import { UsersPage } from "~/features/users/components/UsersPage";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const USER_TABS = ["members", "invitations"] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/users")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(USER_TABS, raw.tab, "members"),
    q: parseOptionalString(raw.q),
    cursor: parseOptionalString(raw.cursor),
  })),
  search: { middlewares: [stripSearchParams({ tab: "members" as const })] },
  beforeLoad: requireCan("users.view"),
  preloadStaleTime: 0,
  loaderDeps: ({ search }) => ({ tab: search.tab, q: search.q, cursor: search.cursor }),
  loader: ({ context, params, deps, preload }) => {
    if (preload) return;
    const { queryClient } = context;
    const { tenantSlug } = params;
    if (deps.tab === "invitations") {
      void queryClient.prefetchQuery(invitationsQuery(tenantSlug));
      void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
    } else {
      void queryClient.prefetchQuery(membersPageQuery(tenantSlug, deps.cursor, deps.q));
    }
  },
  component: UsersRoute,
});

function UsersRoute() {
  const { tenantSlug } = Route.useParams();
  const { tab, q, cursor } = Route.useSearch();
  return <UsersPage tenant={tenantSlug} tab={tab} q={q} cursor={cursor} />;
}
