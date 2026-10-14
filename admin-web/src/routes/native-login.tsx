import { createFileRoute, redirect } from "@tanstack/react-router";
import { z } from "zod";

import { NativeLoginPage } from "~/features/auth/components/NativeLoginPage";
import { restoreSession } from "~/features/auth/session";

// 桌面端在系统浏览器中打开本页；参数原样转发给平台，格式由平台校验。
export const Route = createFileRoute("/native-login")({
  validateSearch: z.object({
    code_challenge: z.string().catch(""),
    code_challenge_method: z.literal("S256").catch("S256"),
    redirect_uri: z.string().catch(""),
    state: z.string().optional(),
  }),
  beforeLoad: async ({ location }) => {
    if (!(await restoreSession().catch(() => false))) {
      throw redirect({ to: "/login", search: { redirect: location.href } });
    }
  },
  component: NativeLoginRoute,
});

function NativeLoginRoute() {
  return <NativeLoginPage request={Route.useSearch()} />;
}
