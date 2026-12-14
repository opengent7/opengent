import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { ServiceAccountsPage } from "~/features/service-accounts/components/ServiceAccountsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/service-accounts")({
  validateSearch: z.object({
    account: z.string().optional(),
    q: z.string().optional(),
    status: z.enum(["active", "disabled"]).optional().catch(undefined),
  }),
  beforeLoad: requireCan("service_accounts.view"),
  component: ServiceAccountsRoute,
});

function ServiceAccountsRoute() {
  const { tenantSlug } = Route.useParams();
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <ServiceAccountsPage
      key={tenantSlug}
      tenant={tenantSlug}
      search={search}
      onSearchChange={(patch) =>
        void navigate({ search: (prev) => ({ ...prev, ...patch }), replace: true })
      }
    />
  );
}
