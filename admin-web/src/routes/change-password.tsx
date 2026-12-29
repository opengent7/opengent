import { createFileRoute, redirect } from "@tanstack/react-router";

import { ensureRouteQueryData } from "~/api/queryClient";
import { meQuery } from "~/features/auth/api";
import { ChangePasswordPage } from "~/features/auth/components/ChangePasswordPage";
import { safeRedirect } from "~/features/auth/redirect";
import { restoreSession } from "~/features/auth/session";
import { defineSearchSchema, parseOptionalString } from "~/lib/searchParams";

export const Route = createFileRoute("/change-password")({
  validateSearch: defineSearchSchema((raw) => ({
    redirect: parseOptionalString(raw.redirect),
  })),
  beforeLoad: async ({ context, location, search }) => {
    if (!(await restoreSession())) {
      throw redirect({ to: "/login", search: { redirect: location.href } });
    }
    const me = await ensureRouteQueryData(context.queryClient, meQuery());
    if (!me.user.must_change_password) {
      const target = safeRedirect(search.redirect);
      throw redirect({ to: target !== "/" ? target : "/account/password", replace: true });
    }
    return { me };
  },
  component: ChangePasswordRoute,
});

function ChangePasswordRoute() {
  const { me } = Route.useRouteContext();
  const { redirect: rawRedirect } = Route.useSearch();
  return (
    <ChangePasswordPage
      forced={me.user.must_change_password}
      redirectTo={safeRedirect(rawRedirect)}
    />
  );
}
