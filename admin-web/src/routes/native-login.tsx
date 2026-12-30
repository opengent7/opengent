import { createFileRoute, redirect } from "@tanstack/react-router";

import { NativeLoginPage } from "~/features/auth/components/NativeLoginPage";
import { restoreSession } from "~/features/auth/session";
import {
  defineSearchSchema,
  parseLiteral,
  parseOptionalString,
  parseString,
} from "~/lib/searchParams";

export const Route = createFileRoute("/native-login")({
  validateSearch: defineSearchSchema((raw) => ({
    code_challenge: parseString(raw.code_challenge, ""),
    code_challenge_method: parseLiteral("S256", raw.code_challenge_method, "S256"),
    redirect_uri: parseString(raw.redirect_uri, ""),
    state: parseOptionalString(raw.state),
  })),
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
