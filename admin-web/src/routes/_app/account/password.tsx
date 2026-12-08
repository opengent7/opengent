import { createFileRoute } from "@tanstack/react-router";

import { setCurrentTenant } from "~/api/client";
import { AccountPasswordPage } from "~/features/auth/components/ChangePasswordPage";
import { setCurrentTimeZone } from "~/lib/format";

export const Route = createFileRoute("/_app/account/password")({
  beforeLoad: ({ context }) => {
    setCurrentTenant(undefined);
    setCurrentTimeZone(context.me.user.timezone);
  },
  component: AccountPasswordPage,
});
