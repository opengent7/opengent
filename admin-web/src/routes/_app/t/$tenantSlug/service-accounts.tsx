import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { ServiceAccountsPage } from "~/features/service-accounts/components/ServiceAccountsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/service-accounts")({
  validateSearch: z.object({
    account: z.string().optional(),
  }),
  beforeLoad: requireCan("service_accounts.view"),
  component: ServiceAccountsRoute,
});

function ServiceAccountsRoute() {
  const { tenantSlug } = Route.useParams();
  const { account } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <ServiceAccountsPage
      key={tenantSlug}
      tenant={tenantSlug}
      selectedId={account}
      onSelectedIdChange={(next) => void navigate({ search: { account: next }, replace: true })}
    />
  );
}
