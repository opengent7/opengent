import { createFileRoute, useNavigate } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { can, isTenantAdmin } from "~/features/access/permissions";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { llmUsageOverviewQuery, llmUsageReportQuery, usageReportQuery } from "~/features/usage/api";
import { UsagePage } from "~/features/usage/components/UsagePage";
import {
  defaultUsageRange,
  type LlmUsageFilters,
  usageRangeDays,
  usageSearch,
  validUsageRange,
} from "~/features/usage/search";
import { resolveTimeZone } from "~/lib/timezones";

export const Route = createFileRoute("/_app/t/$tenantSlug/usage")({
  validateSearch: usageSearch,
  beforeLoad: requireCan("usage.view"),
  preloadStaleTime: 0,
  loaderDeps: ({ search }) => ({ search }),
  loader: ({ context, params, deps, preload }) => {
    if (preload) return;
    const { queryClient, access, me, tenant } = context;
    const { tenantSlug } = params;
    const { search } = deps;
    const canResources = can(access, "resource_usage.view");
    const view = canResources ? search.view : "llm";
    const llmView =
      search.llm_view === "backend_costs" && !isTenantAdmin(access) ? "report" : search.llm_view;
    if (search.project_id && (view === "resources" || llmView !== "backend_costs")) {
      void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
    }
    const tz = search.tz ?? resolveTimeZone(me.user.timezone, tenant.default_timezone);
    const defaults = defaultUsageRange(tz);
    const from = search.from ?? defaults.from;
    const to = search.to ?? defaults.to;
    if (!validUsageRange(from, to)) return;
    if (view === "resources") {
      void queryClient.prefetchQuery(
        usageReportQuery(
          access.tenant.id,
          { group_by: search.group_by, project_id: search.project_id, from, to, tz },
          search.cursor,
        ),
      );
    } else if (llmView === "report") {
      const filters: LlmUsageFilters = {
        from,
        to,
        tz,
        ...(search.project_id ? { project_id: search.project_id } : {}),
      };
      const hourlyAllowed = usageRangeDays(from, to) <= 14;
      const overviewFilters: LlmUsageFilters =
        search.llm_granularity === "hour" && hourlyAllowed
          ? { ...filters, granularity: "hour" }
          : filters;
      void queryClient.prefetchQuery(llmUsageOverviewQuery(access.tenant.id, overviewFilters));
      void queryClient.prefetchQuery(
        llmUsageReportQuery(access.tenant.id, filters, search.llm_group_by, search.llm_cursor),
      );
    }
  },
  component: UsageRoute,
});

function UsageRoute() {
  const navigate = useNavigate({ from: Route.fullPath });
  return (
    <UsagePage
      access={Route.useRouteContext().access}
      search={Route.useSearch()}
      onSearch={(search) => void navigate({ search, replace: true })}
    />
  );
}
