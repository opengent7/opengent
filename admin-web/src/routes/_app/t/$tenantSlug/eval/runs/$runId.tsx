import { createFileRoute } from "@tanstack/react-router";

import { EvalRunDetailPage } from "~/features/agent-eval/components/EvalRunDetailPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/eval/runs/$runId")({
  component: EvalRunDetailRoute,
});

function EvalRunDetailRoute() {
  const { tenantSlug, runId } = Route.useParams();
  return <EvalRunDetailPage tenant={tenantSlug} runId={runId} />;
}
