import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { setCurrentTenant } from "~/api/client";
import { MyModelKeysPage } from "~/features/model-keys/components/MyModelKeysPage";
import { setCurrentTimeZone } from "~/lib/format";

export const Route = createFileRoute("/_app/account/model-keys")({
  validateSearch: z.object({ tenant: z.string().optional(), cursor: z.string().optional() }),
  beforeLoad: ({ context }) => {
    setCurrentTenant(undefined);
    setCurrentTimeZone(context.me.user.timezone);
  },
  component: MyModelKeysRoute,
});

function MyModelKeysRoute() {
  const { tenant, cursor } = Route.useSearch();
  return <MyModelKeysPage tenant={tenant} cursor={cursor} />;
}
