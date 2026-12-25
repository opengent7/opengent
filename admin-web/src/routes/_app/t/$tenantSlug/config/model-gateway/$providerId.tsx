import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import {
  catalogEntriesQuery,
  gatewayAccountsQuery,
  gatewayProviderQuery,
  globalRouteHealthQuery,
  modelSyncQuery,
} from "~/features/model-gateway/api";
import { ProviderDetailPage } from "~/features/model-gateway/components/ProviderDetailPage";
import { PROVIDER_TABS } from "~/features/model-gateway/search";
import { tenantProjectsQuery } from "~/features/tenants/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway/$providerId")({
  validateSearch: z.object({
    tab: z.enum(PROVIDER_TABS).optional().catch(undefined),
  }),
  loaderDeps: ({ search }) => ({ tab: search.tab }),
  loader: ({ context, params, deps }) => {
    const { queryClient } = context;
    const { tenantSlug, providerId } = params;
    void queryClient.prefetchQuery(gatewayProviderQuery(tenantSlug, providerId));
    void queryClient.prefetchQuery(modelSyncQuery(tenantSlug, providerId));
    void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
    if (deps.tab === "models") {
      void queryClient.prefetchQuery(catalogEntriesQuery(tenantSlug, providerId));
    } else if (deps.tab === undefined || deps.tab === "accounts") {
      void queryClient.prefetchQuery(gatewayAccountsQuery(tenantSlug, providerId));
      void queryClient.prefetchQuery(globalRouteHealthQuery(tenantSlug));
    }
  },
  component: ProviderRoute,
});

function ProviderRoute() {
  const { tenantSlug, providerId } = Route.useParams();
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <ProviderDetailPage
      tenant={tenantSlug}
      providerId={providerId}
      tab={tab}
      onTabChange={(next) => void navigate({ search: { tab: next }, replace: true })}
    />
  );
}
