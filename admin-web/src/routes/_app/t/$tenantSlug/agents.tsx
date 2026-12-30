import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { AgentsPage } from "~/features/agents/components/AgentsPage";
import { AGENT_TABS } from "~/features/agents/search";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/t/$tenantSlug/agents")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(AGENT_TABS, raw.tab, "policy"),
  })),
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
