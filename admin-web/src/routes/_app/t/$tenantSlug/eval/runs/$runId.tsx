import { createFileRoute } from "@tanstack/react-router";

import { evalRunDetailQuery } from "~/features/agent-eval/api";
import { EvalRunDetailPage } from "~/features/agent-eval/components/EvalRunDetailPage";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/eval/runs/$runId")({
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    const { queryClient } = context;
    const { tenantSlug, runId } = params;
    void queryClient.prefetchQuery(evalRunDetailQuery(tenantSlug, runId));
    if (preload) return;
    void queryClient.prefetchQuery(allRouteGroupsQuery(tenantSlug));
  },
  component: EvalRunDetailRoute,
});

function EvalRunDetailRoute() {
  const { tenantSlug, runId } = Route.useParams();
  return <EvalRunDetailPage tenant={tenantSlug} runId={runId} />;
}
