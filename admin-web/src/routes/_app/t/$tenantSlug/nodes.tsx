import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { targetsQuery } from "~/features/machines/api";
import { NodesPage } from "~/features/machines/components/NodesPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/nodes")({
  beforeLoad: requireCan("machines.view"),
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    if (preload) return;
    void context.queryClient.prefetchQuery(targetsQuery(params.tenantSlug));
  },
  component: NodesRoute,
});

function NodesRoute() {
  const { tenantSlug } = Route.useParams();
  return <NodesPage tenant={tenantSlug} />;
}
