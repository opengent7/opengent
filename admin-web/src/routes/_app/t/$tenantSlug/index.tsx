import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";

import { tenantHome } from "~/features/access/permissions";
import { DashboardPage } from "~/features/dashboard/components/DashboardPage";
import { defineSearchSchema, parseNumberEnum } from "~/lib/searchParams";

const TREND_DAYS = [7, 30] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/")({
  validateSearch: defineSearchSchema((raw) => ({
    days: parseNumberEnum(TREND_DAYS, raw.days, 7),
  })),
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
