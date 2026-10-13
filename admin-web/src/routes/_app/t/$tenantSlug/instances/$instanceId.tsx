import { createFileRoute } from "@tanstack/react-router";

import { InstanceDetailPage } from "~/features/instances/components/InstanceDetailPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/instances/$instanceId")({
  component: InstanceRoute,
});

function InstanceRoute() {
  const { tenantSlug, instanceId } = Route.useParams();
  return <InstanceDetailPage tenant={tenantSlug} instanceId={instanceId} />;
}
