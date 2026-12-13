import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { MyModelKeysPage } from "~/features/model-keys/components/MyModelKeysPage";

export const Route = createFileRoute("/_app/account/model-keys")({
  validateSearch: z.object({ tenant: z.string().optional(), cursor: z.string().optional() }),
  component: MyModelKeysRoute,
});

function MyModelKeysRoute() {
  const { tenant, cursor } = Route.useSearch();
  return <MyModelKeysPage tenant={tenant} cursor={cursor} />;
}
