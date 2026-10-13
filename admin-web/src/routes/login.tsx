import { createFileRoute, redirect } from "@tanstack/react-router";
import { z } from "zod";

import { LoginPage } from "~/features/auth/components/LoginPage";
import { safeRedirect } from "~/features/auth/redirect";
import { restoreSession } from "~/features/auth/session";

export const Route = createFileRoute("/login")({
  validateSearch: z.object({
    redirect: z.string().optional(),
    sso_error: z.string().optional(),
  }),
  beforeLoad: async ({ search }) => {
    // 已登录（包括 OIDC 登录返回后）直接进入。
    if (await restoreSession().catch(() => false)) {
      throw redirect({ to: safeRedirect(search.redirect) });
    }
  },
  component: LoginRoute,
});

function LoginRoute() {
  const search = Route.useSearch();
  return (
    <LoginPage redirectTo={safeRedirect(search.redirect)} ssoFailed={Boolean(search.sso_error)} />
  );
}
