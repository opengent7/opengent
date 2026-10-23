import { createFileRoute } from "@tanstack/react-router";

import { BuildDetailPage } from "~/features/custom-images/components/BuildDetailPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/custom-images/builds/$buildId")({
  component: BuildRoute,
});

function BuildRoute() {
  const { tenantSlug, buildId } = Route.useParams();
  return <BuildDetailPage tenant={tenantSlug} buildId={buildId} />;
}
