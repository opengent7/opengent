import { createFileRoute, redirect } from "@tanstack/react-router";

import { meQuery } from "~/features/auth/api";
import { ChangePasswordPage } from "~/features/auth/components/ChangePasswordPage";
import { restoreSession } from "~/features/auth/session";

export const Route = createFileRoute("/change-password")({
  beforeLoad: async ({ context, location }) => {
    if (!(await restoreSession())) {
      throw redirect({ to: "/login", search: { redirect: location.href } });
    }
    const me = await context.queryClient.ensureQueryData(meQuery());
    if (!me.user.must_change_password) {
      throw redirect({ to: "/account/password", replace: true });
    }
    return { me };
  },
  component: ChangePasswordRoute,
});

function ChangePasswordRoute() {
  const { me } = Route.useRouteContext();
  return <ChangePasswordPage forced={me.user.must_change_password} />;
}
