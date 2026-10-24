import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { TenantModelKeysPage } from "~/features/model-keys/components/TenantModelKeysPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-virtual-keys")({
  beforeLoad: requireCan("model_gateway.manage"),
  component: ModelVirtualKeysRoute,
});

function ModelVirtualKeysRoute() {
  return <TenantModelKeysPage tenant={Route.useParams().tenantSlug} />;
}
