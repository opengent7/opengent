import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { AgentsPage } from "~/features/agents/components/AgentsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/agents")({
  beforeLoad: requireCan("agents.view"),
  component: AgentsRoute,
});

function AgentsRoute() {
  return <AgentsPage tenant={Route.useParams().tenantSlug} />;
}
