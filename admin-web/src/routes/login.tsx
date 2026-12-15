import { createFileRoute, redirect } from "@tanstack/react-router";
import { z } from "zod";

import { LoginPage } from "~/features/auth/components/LoginPage";
import { safeRedirect } from "~/features/auth/redirect";
import { restoreSession } from "~/features/auth/session";

export const Route = createFileRoute("/login")({
  validateSearch: z.object({
    redirect: z.string().optional(),
    sso_error: z.string().optional(),
    sso_tenant: z.string().optional(),
    return_to: z.string().optional(),
  }),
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
