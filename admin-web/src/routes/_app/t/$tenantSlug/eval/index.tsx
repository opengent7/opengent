import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { EvalSuitesPage } from "~/features/agent-eval/components/EvalSuitesPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/eval/")({
  validateSearch: z.object({ project: z.string().optional() }),
  component: EvalSuitesRoute,
});

function EvalSuitesRoute() {
  const { project } = Route.useSearch();
  return <EvalSuitesPage tenant={Route.useParams().tenantSlug} projectId={project} />;
}
