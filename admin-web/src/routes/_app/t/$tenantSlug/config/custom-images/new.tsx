import { createFileRoute } from "@tanstack/react-router";

import { CreateCustomImagePage } from "~/features/custom-images/components/CreateCustomImagePage";
import { newCustomImageSearch } from "~/features/custom-images/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/custom-images/new")({
  validateSearch: newCustomImageSearch,
  component: NewCustomImageRoute,
});

function NewCustomImageRoute() {
  const { tenantSlug } = Route.useParams();
  const { project, preset, from } = Route.useSearch();
  return (
    <CreateCustomImagePage tenant={tenantSlug} project={project} preset={preset} from={from} />
  );
}
