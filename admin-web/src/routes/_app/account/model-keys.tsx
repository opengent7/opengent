import { createFileRoute } from "@tanstack/react-router";

import { MyModelKeysPage } from "~/features/model-keys/components/MyModelKeysPage";
import { defineSearchSchema, parseOptionalString } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/account/model-keys")({
  validateSearch: defineSearchSchema((raw) => ({
    tenant: parseOptionalString(raw.tenant),
    cursor: parseOptionalString(raw.cursor),
  })),
  component: MyModelKeysRoute,
});

function MyModelKeysRoute() {
  const { tenant, cursor } = Route.useSearch();
  return <MyModelKeysPage tenant={tenant} cursor={cursor} />;
}
