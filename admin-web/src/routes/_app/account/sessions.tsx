import { createFileRoute } from "@tanstack/react-router";

import { setCurrentTenant } from "~/api/client";
import { MySessionsPage } from "~/features/auth/components/MySessionsPage";
import { setCurrentTimeZone } from "~/lib/format";

export const Route = createFileRoute("/_app/account/sessions")({
  beforeLoad: ({ context }) => {
    setCurrentTenant(undefined);
    setCurrentTimeZone(context.me.user.timezone);
  },
  component: MySessionsPage,
});
