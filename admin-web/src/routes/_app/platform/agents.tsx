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

function selectActiveAgentKey(
  items: readonly { key: string }[] | undefined,
  requested: string | undefined,
): string | undefined {
  if (!items || items.length === 0) return undefined;
  return requested && items.some((a) => a.key === requested) ? requested : items[0]?.key;
}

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
    const cachedActiveKey = selectActiveAgentKey(
      queryClient.getQueryData(agentsOpts.queryKey)?.items,
      deps.agent,
    );
    const agentsPrefetch = queryClient.prefetchQuery(agentsOpts);
    void queryClient.prefetchQuery(runtimeCatalogQuery());
    void queryClient.prefetchQuery(agentPackageSettingsQuery());
    if (cachedActiveKey) {
      void queryClient.prefetchQuery(agentVersionsQuery(cachedActiveKey));
    } else {
      void agentsPrefetch.then(() => {
        if (abortController?.signal.aborted) return;
        const activeKey = selectActiveAgentKey(
          queryClient.getQueryData(agentsOpts.queryKey)?.items,
          deps.agent,
        );
        if (activeKey) {
          void queryClient.prefetchQuery(agentVersionsQuery(activeKey));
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
