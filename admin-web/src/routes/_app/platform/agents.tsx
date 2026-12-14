import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { AgentCatalogPage } from "~/features/platform/components/AgentCatalogPage";

export const Route = createFileRoute("/_app/platform/agents")({
  validateSearch: z.object({
    agent: z.string().optional().catch(undefined),
  }),
  component: AgentCatalogRoute,
});

function AgentCatalogRoute() {
  const { agent } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <AgentCatalogPage
      selectedAgent={agent}
      onSelectAgent={(next) => void navigate({ search: { agent: next }, replace: true })}
    />
  );
}
