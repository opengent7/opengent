import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { PluginsPage } from "~/features/model-gateway/components/PluginsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway-plugins")({
  beforeLoad: requireCan("model_gateway.manage"),
  component: ModelGatewayPluginsRoute,
});

function ModelGatewayPluginsRoute() {
  return <PluginsPage tenant={Route.useParams().tenantSlug} />;
}
