import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { POOL_TENANT } from "~/features/machines/api";
import { TargetDetailPage } from "~/features/machines/components/TargetDetailPage";
import { POOL_TARGET_TABS } from "~/features/machines/search";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/platform/pool/$targetId")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(POOL_TARGET_TABS, raw.tab, "nodes"),
  })),
  search: { middlewares: [stripSearchParams({ tab: "nodes" as const })] },
  component: PoolTargetRoute,
});

function PoolTargetRoute() {
  const { targetId } = Route.useParams();
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <TargetDetailPage
      tenant={POOL_TENANT}
      targetId={targetId}
      tab={tab}
      onTabChange={(next) => {
        if (
          next === "nodes" ||
          next === "reclaimable" ||
          next === "grants" ||
          next === "settings"
        ) {
          void navigate({ search: { tab: next }, replace: true });
        }
      }}
    />
  );
}
