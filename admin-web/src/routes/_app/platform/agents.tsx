import { createFileRoute } from "@tanstack/react-router";

import { AgentCatalogPage } from "~/features/platform/components/AgentCatalogPage";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const AGENT_STATUSES = [
  "discovered",
  "testing",
  "verified",
  "published",
  "deprecated",
  "blocked",
] as const;
const AGENT_CHANNELS = ["stable", "beta"] as const;

export const Route = createFileRoute("/_app/platform/agents")({
  validateSearch: defineSearchSchema((raw) => ({
    agent: parseOptionalString(raw.agent),
    status: parseEnum(AGENT_STATUSES, raw.status),
    channel: parseEnum(AGENT_CHANNELS, raw.channel),
  })),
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
