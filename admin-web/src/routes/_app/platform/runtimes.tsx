import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { RuntimesPage } from "~/features/platform/components/RuntimesPage";
import { RUNTIME_TABS } from "~/features/platform/search";

export const Route = createFileRoute("/_app/platform/runtimes")({
  validateSearch: z.object({
    tab: z.enum(RUNTIME_TABS).catch("versions").default("versions"),
  }),
  search: { middlewares: [stripSearchParams({ tab: "versions" as const })] },
  component: RuntimesRoute,
});

function RuntimesRoute() {
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <RuntimesPage
      tab={tab}
      onTabChange={(next) => void navigate({ search: { tab: next }, replace: true })}
    />
  );
}
