import { createFileRoute, Outlet, redirect } from "@tanstack/react-router";

import { setCurrentTenant } from "~/api/client";
import { setCurrentTimeZone } from "~/lib/format";

/** 平台区：只有超级管理员（需求文档 §10.1）。 */
export const Route = createFileRoute("/_app/platform")({
  beforeLoad: ({ context }) => {
    if (!context.me.user.is_super_admin) throw redirect({ to: "/" });
    setCurrentTenant(undefined);
    setCurrentTimeZone(context.me.user.timezone);
  },
  component: Outlet,
});
