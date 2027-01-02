import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { secretsQuery } from "~/features/config/api";
import { SecretsPage } from "~/features/config/components/SecretsPage";
import { tenantProjectsQuery } from "~/features/tenants/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/secrets")({
  beforeLoad: requireCan("config.view"),
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    if (preload) return;
    const { queryClient } = context;
    const { tenantSlug } = params;
    void queryClient.prefetchQuery(secretsQuery(tenantSlug, { scope: "tenant" }));
    void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
  },
  component: SecretsRoute,
});

function SecretsRoute() {
  return <SecretsPage tenant={Route.useParams().tenantSlug} />;
}
