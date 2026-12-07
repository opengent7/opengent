import { createFileRoute, Outlet, redirect } from "@tanstack/react-router";

import { setCurrentTenant } from "~/api/client";
import { setCurrentTimeZone } from "~/lib/format";

export const Route = createFileRoute("/_app/platform")({
  beforeLoad: ({ context }) => {
    if (!context.me.user.is_super_admin) throw redirect({ to: "/" });
    setCurrentTenant(undefined);
    setCurrentTimeZone(context.me.user.timezone);
  },
  component: Outlet,
});
