import { createFileRoute, redirect } from "@tanstack/react-router";

import { ensureRouteQueryData } from "~/api/queryClient";
import { meQuery } from "~/features/auth/api";
import { NoAccessPage } from "~/features/auth/components/NoAccessPage";
import { restoreSession } from "~/features/auth/session";
import { defineSearchSchema, parseOptionalString } from "~/lib/searchParams";

export const Route = createFileRoute("/no-access")({
  validateSearch: defineSearchSchema((raw) => ({
    tenant: parseOptionalString(raw.tenant),
  })),
  beforeLoad: async ({ context, location }) => {
    if (!(await restoreSession())) {
      throw redirect({ to: "/login", search: { redirect: location.href } });
    }
    const me = await ensureRouteQueryData(context.queryClient, meQuery());
    if (me.user.must_change_password) {
      throw redirect({ to: "/change-password", search: { redirect: location.href } });
    }
    return { me };
  },
  component: NoAccessRoute,
});

function NoAccessRoute() {
  const { me } = Route.useRouteContext();
  const { tenant } = Route.useSearch();
  return <NoAccessPage me={me} tenantSlug={tenant} />;
}
