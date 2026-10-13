import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { TARGET_TABS, TargetDetailPage } from "~/features/machines/components/TargetDetailPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/targets/$targetId")({
  validateSearch: z.object({ tab: z.enum(TARGET_TABS).catch("nodes").default("nodes") }),
  search: { middlewares: [stripSearchParams({ tab: "nodes" as const })] },
  component: TargetRoute,
});

function TargetRoute() {
  const { tenantSlug, targetId } = Route.useParams();
  const { tab } = Route.useSearch();
  return <TargetDetailPage tenant={tenantSlug} targetId={targetId} tab={tab} />;
}
