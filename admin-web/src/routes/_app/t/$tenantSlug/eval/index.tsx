import { createFileRoute } from "@tanstack/react-router";

import { EvalSuitesPage } from "~/features/agent-eval/components/EvalSuitesPage";
import { defineSearchSchema, parseOptionalString } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/t/$tenantSlug/eval/")({
  validateSearch: defineSearchSchema((raw) => ({
    project: parseOptionalString(raw.project),
  })),
  component: EvalSuitesRoute,
});

function EvalSuitesRoute() {
  const { project } = Route.useSearch();
  return <EvalSuitesPage tenant={Route.useParams().tenantSlug} projectId={project} />;
}
