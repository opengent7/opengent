import { createFileRoute } from "@tanstack/react-router";

import { setCurrentTenant } from "~/api/client";
import { MyModelKeysPage } from "~/features/model-keys/components/MyModelKeysPage";
import { setCurrentTimeZone } from "~/lib/format";

export const Route = createFileRoute("/_app/account/model-keys")({
  beforeLoad: ({ context }) => {
    setCurrentTenant(undefined);
    setCurrentTimeZone(context.me.user.timezone);
  },
  component: MyModelKeysPage,
});
