import { createFileRoute } from "@tanstack/react-router";

import { runtimeCatalogQuery } from "~/api/runtimes";
import {
  agentPackageSettingsQuery,
  agentsQuery,
  agentVersionsQuery,
} from "~/features/platform/api";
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
  preloadStaleTime: 0,
  loaderDeps: ({ search }) => ({ agent: search.agent }),
  loader: ({ context, deps, abortController, preload }) => {
    if (preload) return;
    const { queryClient } = context;
    const agentsOpts = agentsQuery();
    const agentsPrefetch = queryClient.prefetchQuery(agentsOpts);
    void queryClient.prefetchQuery(runtimeCatalogQuery());
    void queryClient.prefetchQuery(agentPackageSettingsQuery());
    if (deps.agent) {
      void queryClient.prefetchQuery(agentVersionsQuery(deps.agent));
    } else {
      void agentsPrefetch.then(() => {
        if (abortController?.signal.aborted) return;
        const firstKey = queryClient.getQueryData(agentsOpts.queryKey)?.items?.[0]?.key;
        if (firstKey) {
          void queryClient.prefetchQuery(agentVersionsQuery(firstKey));
        }
      });
    }
  },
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
