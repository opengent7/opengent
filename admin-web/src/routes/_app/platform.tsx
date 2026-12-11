import { createFileRoute, Outlet, redirect } from "@tanstack/react-router";

import { setCurrentTenant } from "~/api/client";
import { useShellStore } from "~/features/shell/store";
import { setCurrentTimeZone } from "~/lib/format";

export const Route = createFileRoute("/_app/platform")({
  beforeLoad: ({ context, preload }) => {
    if (!context.me.user.is_super_admin) {
      if (!preload) useShellStore.getState().notifyPermissionDenied();
      throw redirect({ to: "/" });
    }
    setCurrentTenant(undefined);
    setCurrentTimeZone(context.me.user.timezone);
  },
  component: Outlet,
});
