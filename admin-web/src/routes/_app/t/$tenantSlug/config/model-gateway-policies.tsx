import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { PoliciesPage } from "~/features/model-gateway/components/PoliciesPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway-policies")({
  beforeLoad: requireCan("model_gateway_policy.read"),
  validateSearch: z.object({ cursor: z.string().optional() }),
  component: ModelGatewayPoliciesRoute,
});

function ModelGatewayPoliciesRoute() {
  return <PoliciesPage tenant={Route.useParams().tenantSlug} cursor={Route.useSearch().cursor} />;
}
