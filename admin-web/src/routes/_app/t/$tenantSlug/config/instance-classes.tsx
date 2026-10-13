import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { InstanceClassesPage } from "~/features/config/components/InstanceClassesPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/instance-classes")({
  beforeLoad: requireCan("config.view"),
  component: () => <InstanceClassesPage tenant={Route.useParams().tenantSlug} />,
});
