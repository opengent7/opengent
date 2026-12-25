import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { RuntimesPage } from "~/features/platform/components/RuntimesPage";
import { RUNTIME_TABS } from "~/features/platform/search";

export const Route = createFileRoute("/_app/platform/runtimes")({
  validateSearch: z.object({
    tab: z.enum(RUNTIME_TABS).catch("versions").default("versions"),
    status: z.enum(["testing", "published", "deprecated", "blocked"]).optional().catch(undefined),
  }),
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
