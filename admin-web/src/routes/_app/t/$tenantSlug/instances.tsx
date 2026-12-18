import { createFileRoute, Outlet } from "@tanstack/react-router";

export const Route = createFileRoute("/_app/t/$tenantSlug/instances")({
  component: Outlet,
});
