import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { RuntimesPage } from "~/features/platform/components/RuntimesPage";
import { RUNTIME_TABS } from "~/features/platform/search";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

const RUNTIME_STATUSES = ["testing", "published", "deprecated", "blocked"] as const;

export const Route = createFileRoute("/_app/platform/runtimes")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(RUNTIME_TABS, raw.tab, "versions"),
    status: parseEnum(RUNTIME_STATUSES, raw.status),
  })),
  search: { middlewares: [stripSearchParams({ tab: "versions" as const })] },
  component: RuntimesRoute,
});

function RuntimesRoute() {
  const { tab, status } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <RuntimesPage
      tab={tab}
      status={status}
      onTabChange={(next) => void navigate({ search: { tab: next, status }, replace: true })}
      onStatusChange={(next) => void navigate({ search: { tab, status: next }, replace: true })}
    />
  );
}
