import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { CreateCustomImagePage } from "~/features/custom-images/components/CreateCustomImagePage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/custom-images/new")({
  validateSearch: z.object({ project: z.string().optional() }),
  component: NewCustomImageRoute,
});

function NewCustomImageRoute() {
  const { tenantSlug } = Route.useParams();
  const { project } = Route.useSearch();
  return <CreateCustomImagePage tenant={tenantSlug} project={project} />;
}
