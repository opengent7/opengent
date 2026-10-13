import { createFileRoute } from "@tanstack/react-router";

import { TargetsPage } from "~/features/machines/components/TargetsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/targets/")({
  component: TargetsRoute,
});

function TargetsRoute() {
  const { tenantSlug } = Route.useParams();
  return <TargetsPage tenant={tenantSlug} />;
}
