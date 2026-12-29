import { createFileRoute } from "@tanstack/react-router";

import { EvalSuiteDetailPage } from "~/features/agent-eval/components/EvalSuiteDetailPage";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

const SUITE_TABS = ["runs", "fixtures"] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/eval/suites/$suiteId")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(SUITE_TABS, raw.tab),
  })),
  component: EvalSuiteDetailRoute,
});

function EvalSuiteDetailRoute() {
  const { tenantSlug, suiteId } = Route.useParams();
  const { tab } = Route.useSearch();
  return <EvalSuiteDetailPage tenant={tenantSlug} suiteId={suiteId} tab={tab ?? "runs"} />;
}
