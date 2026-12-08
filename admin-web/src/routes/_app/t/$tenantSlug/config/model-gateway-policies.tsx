import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { PoliciesPage } from "~/features/model-gateway/components/PoliciesPage";
import { POLICIES_TABS } from "~/features/model-gateway/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway-policies")({
  beforeLoad: requireCan("model_gateway_policy.read"),
  validateSearch: z.object({
    tab: z.enum(POLICIES_TABS).catch("rules").default("rules"),
    cursor: z.string().optional(),
  }),
  search: { middlewares: [stripSearchParams({ tab: "rules" as const })] },
  component: ModelGatewayPoliciesRoute,
});

function ModelGatewayPoliciesRoute() {
  const { tenantSlug } = Route.useParams();
  const { tab, cursor } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <PoliciesPage
      tenant={tenantSlug}
      tab={tab}
      cursor={cursor}
      onTabChange={(next) => void navigate({ search: { tab: next }, replace: true })}
    />
  );
}
