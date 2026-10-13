import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { QuotasPage } from "~/features/config/components/QuotasPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/quotas")({
  beforeLoad: requireCan("config.view"),
  component: () => <QuotasPage tenant={Route.useParams().tenantSlug} />,
});
