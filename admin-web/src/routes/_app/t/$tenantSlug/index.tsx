import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";

import { can, tenantHome } from "~/features/access/permissions";
import { dashboardAuditQuery } from "~/features/audit/api";
import { tenantQuotaQuery } from "~/features/config/api";
import { dashboardOperationsQuery, dashboardUsageQuery } from "~/features/dashboard/api";
import { DashboardPage } from "~/features/dashboard/components/DashboardPage";
import { targetsQuery } from "~/features/machines/api";
import { llmUsageOverviewQuery } from "~/features/usage/api";
import { usagePresetRange } from "~/features/usage/search";
import { defineSearchSchema, parseNumberEnum } from "~/lib/searchParams";
import { resolveTimeZone } from "~/lib/timezones";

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
  preloadStaleTime: 0,
  loaderDeps: ({ search }) => ({ days: search.days }),
  loader: ({ context, params, deps, preload }) => {
    if (preload) return;
    const { queryClient, access, me, tenant } = context;
    const { tenantSlug } = params;
    const tz = resolveTimeZone(me.user.timezone, tenant.default_timezone);
    void queryClient.prefetchQuery(targetsQuery(tenantSlug));
    void queryClient.prefetchQuery(tenantQuotaQuery(tenantSlug));
    void queryClient.prefetchQuery(dashboardUsageQuery(tenantSlug, tz, deps.days));
    if (can(access, "usage.view")) {
      const llmRange = usagePresetRange(deps.days === 7 ? "7d" : "30d", tz);
      void queryClient.prefetchQuery({
        ...llmUsageOverviewQuery(access.tenant.id, {
          from: llmRange.from,
          to: llmRange.to,
          tz,
        }),
        retry: false,
      });
    }
    if (can(access, "instances.view")) {
      void queryClient.prefetchQuery(dashboardOperationsQuery(tenantSlug, "user"));
    }
    if (can(access, "audit.view")) {
      void queryClient.prefetchQuery(dashboardAuditQuery(tenantSlug, 6));
    }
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
