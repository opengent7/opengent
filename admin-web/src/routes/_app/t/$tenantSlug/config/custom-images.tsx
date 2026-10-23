import { createFileRoute, Outlet } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/custom-images")({
  beforeLoad: requireCan("custom_images.view"),
  component: Outlet,
});
