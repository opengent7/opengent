import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { tenantHome } from "~/features/access/permissions";
import { DashboardPage } from "~/features/dashboard/components/DashboardPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/")({
  validateSearch: z.object({
    days: z.coerce
      .number()
      .pipe(z.union([z.literal(7), z.literal(30)]))
      .catch(7)
      .default(7),
  }),
  search: { middlewares: [stripSearchParams({ days: 7 as const })] },
  beforeLoad: ({ context }) => {
    const home = tenantHome(context.access);
    const tenantSlug = context.access.tenant.slug;
    if (home === "projects")
      throw redirect({ to: "/t/$tenantSlug/projects", params: { tenantSlug } });
    if (home === "audit") throw redirect({ to: "/t/$tenantSlug/audit", params: { tenantSlug } });
  },
  component: DashboardRoute,
});

function DashboardRoute() {
  const { tenantSlug } = Route.useParams();
  const { days } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <DashboardPage
      tenant={tenantSlug}
      days={days}
      onDaysChange={(next) => void navigate({ search: { days: next }, replace: true })}
    />
  );
}
