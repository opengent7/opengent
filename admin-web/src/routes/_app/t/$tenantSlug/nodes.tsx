import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { NodesPage } from "~/features/machines/components/NodesPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/nodes")({
  beforeLoad: requireCan("machines.view"),
  component: NodesRoute,
});

function NodesRoute() {
  const { tenantSlug } = Route.useParams();
  return <NodesPage tenant={tenantSlug} />;
}
