import { createFileRoute, Outlet } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway")({
  beforeLoad: requireCan("model_gateway.manage"),
  component: Outlet,
});
