import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { ServiceAccountsPage } from "~/features/service-accounts/components/ServiceAccountsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/service-accounts")({
  beforeLoad: requireCan("service_accounts.view"),
  component: ServiceAccountsRoute,
});

function ServiceAccountsRoute() {
  const { tenantSlug } = Route.useParams();
  return <ServiceAccountsPage key={tenantSlug} tenant={tenantSlug} />;
}
