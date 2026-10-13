import { createFileRoute, redirect } from "@tanstack/react-router";

import { meQuery } from "~/features/auth/api";
import { restoreSession } from "~/features/auth/session";
import { AppShell } from "~/features/shell/components/AppShell";

/** 已登录区域：恢复会话、加载当前用户；需要修改初始密码时先去改密码（需求文档 §6.2）。 */
export const Route = createFileRoute("/_app")({
  beforeLoad: async ({ context, location }) => {
    if (!(await restoreSession())) {
      throw redirect({ to: "/login", search: { redirect: location.href } });
    }
    const me = await context.queryClient.ensureQueryData(meQuery());
    if (me.user.must_change_password) throw redirect({ to: "/change-password" });
    return { me };
  },
  component: AppShell,
});
