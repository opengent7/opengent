import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { GatewayHealthOverviewPage } from "~/features/model-gateway/components/GatewayHealthOverviewPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway-health")({
  beforeLoad: requireCan("model_gateway.manage"),
  component: ModelGatewayHealthRoute,
});

function ModelGatewayHealthRoute() {
  return <GatewayHealthOverviewPage tenant={Route.useParams().tenantSlug} />;
}
