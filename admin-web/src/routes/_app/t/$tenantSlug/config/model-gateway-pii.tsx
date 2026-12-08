import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { PIIMaskingPage } from "~/features/model-gateway/components/PIIMaskingPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway-pii")({
  beforeLoad: requireCan("model_gateway.manage"),
  component: ModelGatewayPiiRoute,
});

function ModelGatewayPiiRoute() {
  return <PIIMaskingPage tenant={Route.useParams().tenantSlug} />;
}
