import { createFileRoute } from "@tanstack/react-router";

import { evalRunDetailQuery } from "~/features/agent-eval/api";
import { EvalRunDetailPage } from "~/features/agent-eval/components/EvalRunDetailPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/eval/runs/$runId")({
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    if (preload) return;
    const { queryClient } = context;
    const { tenantSlug, runId } = params;
    void queryClient.prefetchQuery(evalRunDetailQuery(tenantSlug, runId));
  },
  component: EvalRunDetailRoute,
});

function EvalRunDetailRoute() {
  const { tenantSlug, runId } = Route.useParams();
  return <EvalRunDetailPage tenant={tenantSlug} runId={runId} />;
}
