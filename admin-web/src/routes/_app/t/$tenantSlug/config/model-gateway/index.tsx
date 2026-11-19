import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { ProvidersPage } from "~/features/model-gateway/components/ProvidersPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway/")({
  validateSearch: z.object({ cursor: z.string().optional() }),
  component: ModelGatewayRoute,
});

function ModelGatewayRoute() {
  return <ProvidersPage tenant={Route.useParams().tenantSlug} cursor={Route.useSearch().cursor} />;
}
