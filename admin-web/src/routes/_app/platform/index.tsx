import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { runtimeCatalogQuery } from "~/api/runtimes";
import {
  agentsQuery,
  platformOverviewQuery,
  suspendedTenantsQuery,
  systemSettingsQuery,
} from "~/features/platform/api";
import { PlatformOverviewPage } from "~/features/platform/components/PlatformOverviewPage";
import { defineSearchSchema, parseNumberEnum } from "~/lib/searchParams";
import { resolveTimeZone } from "~/lib/timezones";

const TREND_DAYS = [7, 30] as const;

export const Route = createFileRoute("/_app/platform/")({
  validateSearch: defineSearchSchema((raw) => ({
    days: parseNumberEnum(TREND_DAYS, raw.days, 7),
  })),
  search: { middlewares: [stripSearchParams({ days: 7 as const })] },
  preloadStaleTime: 0,
  loaderDeps: ({ search }) => ({ days: search.days }),
  loader: ({ context, deps, preload }) => {
    if (preload) return;
    const { queryClient, me } = context;
    const tz = resolveTimeZone(me.user.timezone);
    void queryClient.prefetchQuery(platformOverviewQuery(tz, deps.days));
    void queryClient.prefetchQuery(suspendedTenantsQuery());
    void queryClient.prefetchQuery(runtimeCatalogQuery());
    void queryClient.prefetchQuery(agentsQuery());
    void queryClient.prefetchQuery(systemSettingsQuery());
  },
  component: PlatformOverviewRoute,
});

function PlatformOverviewRoute() {
  const { days } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <PlatformOverviewPage
      days={days}
      onDaysChange={(next) => void navigate({ search: { days: next }, replace: true })}
    />
  );
}
