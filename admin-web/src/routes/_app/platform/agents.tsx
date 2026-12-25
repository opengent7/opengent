import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { AgentCatalogPage } from "~/features/platform/components/AgentCatalogPage";

export const Route = createFileRoute("/_app/platform/agents")({
  validateSearch: z.object({
    agent: z.string().optional().catch(undefined),
    status: z
      .enum(["discovered", "testing", "verified", "published", "deprecated", "blocked"])
      .optional()
      .catch(undefined),
    channel: z.enum(["stable", "beta"]).optional().catch(undefined),
  }),
  component: AgentCatalogRoute,
});

function AgentCatalogRoute() {
  const { agent, status, channel } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <AgentCatalogPage
      selectedAgent={agent}
      status={status}
      channel={channel}
      onSelectAgent={(next) =>
        void navigate({ search: { agent: next, status, channel }, replace: true })
      }
      onFilterChange={(next) =>
        void navigate({
          search: { agent, status: next.status, channel: next.channel },
          replace: true,
        })
      }
    />
  );
}
