import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { PlatformOverviewPage } from "~/features/platform/components/PlatformOverviewPage";
import { defineSearchSchema, parseNumberEnum } from "~/lib/searchParams";

const TREND_DAYS = [7, 30] as const;

export const Route = createFileRoute("/_app/platform/")({
  validateSearch: defineSearchSchema((raw) => ({
    days: parseNumberEnum(TREND_DAYS, raw.days, 7),
  })),
  search: { middlewares: [stripSearchParams({ days: 7 as const })] },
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
