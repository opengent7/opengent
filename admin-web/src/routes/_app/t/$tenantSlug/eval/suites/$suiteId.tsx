import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { EvalSuiteDetailPage } from "~/features/agent-eval/components/EvalSuiteDetailPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/eval/suites/$suiteId")({
  validateSearch: z.object({
    tab: z.enum(["runs", "fixtures"]).optional(),
  }),
  component: EvalSuiteDetailRoute,
});

function EvalSuiteDetailRoute() {
  const { tenantSlug, suiteId } = Route.useParams();
  const { tab } = Route.useSearch();
  return <EvalSuiteDetailPage tenant={tenantSlug} suiteId={suiteId} tab={tab ?? "runs"} />;
}
