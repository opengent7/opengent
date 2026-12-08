import { createFileRoute, redirect } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway-health")({
  beforeLoad: (args) => {
    requireCan("model_gateway.manage")(args);
    throw redirect({
      to: "/t/$tenantSlug/config/route-groups",
      params: { tenantSlug: args.params.tenantSlug },
      search: { view: "health" },
      replace: true,
    });
  },
});
