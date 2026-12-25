import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { invitationsQuery, membersPageQuery } from "~/features/users/api";
import { UsersPage } from "~/features/users/components/UsersPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/users")({
  validateSearch: z.object({
    tab: z.enum(["members", "invitations"]).catch("members").default("members"),
    q: z.string().optional(),
    cursor: z.string().optional(),
  }),
  search: { middlewares: [stripSearchParams({ tab: "members" as const })] },
  beforeLoad: requireCan("users.view"),
  loaderDeps: ({ search }) => ({ tab: search.tab, q: search.q, cursor: search.cursor }),
  loader: ({ context, params, deps }) => {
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
