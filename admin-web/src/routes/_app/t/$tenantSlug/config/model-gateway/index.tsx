import { createFileRoute } from "@tanstack/react-router";

import { ProvidersPage } from "~/features/model-gateway/components/ProvidersPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway/")({
  component: ModelGatewayRoute,
});

function ModelGatewayRoute() {
  return <ProvidersPage tenant={Route.useParams().tenantSlug} />;
}
