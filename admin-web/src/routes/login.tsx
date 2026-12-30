import { createFileRoute, redirect } from "@tanstack/react-router";

import { LoginPage } from "~/features/auth/components/LoginPage";
import { safeRedirect } from "~/features/auth/redirect";
import { restoreSession } from "~/features/auth/session";
import { defineSearchSchema, parseOptionalString } from "~/lib/searchParams";

export const Route = createFileRoute("/login")({
  validateSearch: defineSearchSchema((raw) => ({
    redirect: parseOptionalString(raw.redirect),
    sso_error: parseOptionalString(raw.sso_error),
    sso_tenant: parseOptionalString(raw.sso_tenant),
    return_to: parseOptionalString(raw.return_to),
  })),
  beforeLoad: async ({ search }) => {
    if (search.sso_tenant) return;
    if (await restoreSession().catch(() => false)) {
      throw redirect({ to: safeRedirect(search.redirect) });
    }
  },
  component: LoginRoute,
});

function LoginRoute() {
  const search = Route.useSearch();
  return (
    <LoginPage
      redirectTo={safeRedirect(search.redirect)}
      ssoError={search.sso_error}
      ssoTenant={search.sso_tenant}
      ssoReturnTo={search.return_to}
    />
  );
}
