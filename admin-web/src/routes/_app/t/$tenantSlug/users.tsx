import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { UsersPage } from "~/features/users/components/UsersPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/users")({
  validateSearch: z.object({
    tab: z.enum(["members", "invitations"]).catch("members").default("members"),
    q: z.string().optional(),
    cursor: z.string().optional(),
  }),
  search: { middlewares: [stripSearchParams({ tab: "members" as const })] },
  beforeLoad: requireCan("users.view"),
  component: UsersRoute,
});

function UsersRoute() {
  const { tenantSlug } = Route.useParams();
  const { tab, q, cursor } = Route.useSearch();
  return <UsersPage tenant={tenantSlug} tab={tab} q={q} cursor={cursor} />;
}
