import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { AgentsPage } from "~/features/agents/components/AgentsPage";
import { AGENT_TABS } from "~/features/agents/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/agents")({
  validateSearch: z.object({
    tab: z.enum(AGENT_TABS).catch("policy").default("policy"),
  }),
  search: { middlewares: [stripSearchParams({ tab: "policy" as const })] },
  beforeLoad: requireCan("agents.view"),
  component: AgentsRoute,
});

function AgentsRoute() {
  const { tenantSlug } = Route.useParams();
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <AgentsPage
      tenant={tenantSlug}
      tab={tab}
      onTabChange={(next) => void navigate({ search: { tab: next }, replace: true })}
    />
  );
}
