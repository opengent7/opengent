import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { ServiceAccountsPage } from "~/features/service-accounts/components/ServiceAccountsPage";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const SERVICE_ACCOUNT_STATUSES = ["active", "disabled"] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/service-accounts")({
  validateSearch: defineSearchSchema((raw) => ({
    account: parseOptionalString(raw.account),
    q: parseOptionalString(raw.q),
    status: parseEnum(SERVICE_ACCOUNT_STATUSES, raw.status),
  })),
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
