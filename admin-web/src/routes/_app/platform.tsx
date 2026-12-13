import { createFileRoute, Outlet, redirect } from "@tanstack/react-router";

import { useShellStore } from "~/features/shell/store";

export const Route = createFileRoute("/_app/platform")({
  beforeLoad: ({ context, preload }) => {
    if (!context.me.user.is_super_admin) {
      if (!preload) useShellStore.getState().notifyPermissionDenied();
      throw redirect({ to: "/" });
    }
  },
  component: Outlet,
});
