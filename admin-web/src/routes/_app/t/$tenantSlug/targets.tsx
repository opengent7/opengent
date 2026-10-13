import { createFileRoute, Outlet } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";

export const Route = createFileRoute("/_app/t/$tenantSlug/targets")({
  beforeLoad: requireCan("machines.view"),
  component: Outlet,
});
