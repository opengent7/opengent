import { createFileRoute } from "@tanstack/react-router";

import { OperationDetailPage } from "~/features/operations/components/OperationDetailPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/operations/$operationId")({
  component: OperationRoute,
});

function OperationRoute() {
  const { tenantSlug, operationId } = Route.useParams();
  return <OperationDetailPage tenant={tenantSlug} operationId={operationId} />;
}
