import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { LifecyclePage } from "~/features/config/components/LifecyclePage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/lifecycle")({
  beforeLoad: requireCan("config.view"),
  component: () => <LifecyclePage tenant={Route.useParams().tenantSlug} />,
});
