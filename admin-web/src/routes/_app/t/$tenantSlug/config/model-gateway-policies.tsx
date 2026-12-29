import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { can } from "~/features/access/permissions";
import { PoliciesPage } from "~/features/model-gateway/components/PoliciesPage";
import { POLICIES_TABS } from "~/features/model-gateway/search";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const requirePolicyRead = requireCan("model_gateway_policy.read");

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway-policies")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(POLICIES_TABS, raw.tab, "rules"),
    cursor: parseOptionalString(raw.cursor),
  })),
  beforeLoad: ({ context, search, preload }) => {
    requirePolicyRead({ context, preload });
    if (search.tab === "pii" && !can(context.access, "model_gateway.manage")) {
      throw redirect({
        to: "/t/$tenantSlug/config/model-gateway-policies",
        params: { tenantSlug: context.access.tenant.slug },
        search: { tab: "rules", cursor: search.cursor },
        replace: true,
      });
    }
  },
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
