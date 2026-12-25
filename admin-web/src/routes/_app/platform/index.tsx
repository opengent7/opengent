import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { PlatformOverviewPage } from "~/features/platform/components/PlatformOverviewPage";

export const Route = createFileRoute("/_app/platform/")({
  validateSearch: z.object({
    days: z.coerce
      .number()
      .pipe(z.union([z.literal(7), z.literal(30)]))
      .catch(7)
      .default(7),
  }),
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
