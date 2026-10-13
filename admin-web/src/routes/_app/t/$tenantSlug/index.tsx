import { createFileRoute, redirect } from "@tanstack/react-router";

import { SectionPlaceholder } from "~/components/SectionPlaceholder";
import { tenantHome } from "~/features/access/permissions";

export const Route = createFileRoute("/_app/t/$tenantSlug/")({
  beforeLoad: ({ context }) => {
    const home = tenantHome(context.access);
    const tenantSlug = context.access.tenant.slug;
    if (home === "projects")
      throw redirect({ to: "/t/$tenantSlug/projects", params: { tenantSlug } });
    if (home === "audit") throw redirect({ to: "/t/$tenantSlug/audit", params: { tenantSlug } });
  },
  component: () => <SectionPlaceholder navKey="dashboard" />,
});
