import { createFileRoute, redirect } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway-pii")({
  beforeLoad: (args) => {
    requireCan("model_gateway.manage")(args);
    throw redirect({
      to: "/t/$tenantSlug/config/model-gateway-policies",
      params: { tenantSlug: args.params.tenantSlug },
      search: { tab: "pii" },
      replace: true,
    });
  },
});
