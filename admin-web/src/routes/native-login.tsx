import { createFileRoute, redirect } from "@tanstack/react-router";
import { z } from "zod";

import { NativeLoginPage } from "~/features/auth/components/NativeLoginPage";
import { restoreSession } from "~/features/auth/session";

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
