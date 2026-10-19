import { createFileRoute } from "@tanstack/react-router";

import { setCurrentTenant } from "~/api/client";
import { APITokensPage } from "~/features/api-tokens/components/APITokensPage";
import { setCurrentTimeZone } from "~/lib/format";

export const Route = createFileRoute("/_app/account/api-tokens")({
  beforeLoad: ({ context }) => {
    setCurrentTenant(undefined);
    setCurrentTimeZone(context.me.user.timezone);
  },
  component: APITokensPage,
});
