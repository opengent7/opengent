import { createFileRoute, redirect } from "@tanstack/react-router";

import { tenantHome } from "~/features/access/permissions";
import { DashboardPage } from "~/features/dashboard/components/DashboardPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/")({
  beforeLoad: ({ context }) => {
    const home = tenantHome(context.access);
    const tenantSlug = context.access.tenant.slug;
    if (home === "projects")
      throw redirect({ to: "/t/$tenantSlug/projects", params: { tenantSlug } });
    if (home === "audit") throw redirect({ to: "/t/$tenantSlug/audit", params: { tenantSlug } });
  },
  component: () => <DashboardPage tenant={Route.useParams().tenantSlug} />,
});
