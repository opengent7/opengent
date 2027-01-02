import { createFileRoute } from "@tanstack/react-router";

import { operationQuery } from "~/features/operations/api";
import { OperationDetailPage } from "~/features/operations/components/OperationDetailPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/operations/$operationId")({
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    if (preload) return;
    void context.queryClient.prefetchQuery(operationQuery(params.tenantSlug, params.operationId));
  },
  component: OperationRoute,
});

function OperationRoute() {
  const { tenantSlug, operationId } = Route.useParams();
  return <OperationDetailPage tenant={tenantSlug} operationId={operationId} />;
}
