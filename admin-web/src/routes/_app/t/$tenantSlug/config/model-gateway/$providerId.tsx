import type { QueryClient } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";

import {
  catalogEntriesQuery,
  gatewayAccountsQuery,
  type GatewayProvider,
  gatewayProviderQuery,
  globalRouteHealthQuery,
  modelGatewayKeys,
  modelSyncQuery,
} from "~/features/model-gateway/api";
import { ProviderDetailPage } from "~/features/model-gateway/components/ProviderDetailPage";
import { PROVIDER_TABS } from "~/features/model-gateway/search";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

function findCachedProviderKind(
  queryClient: QueryClient,
  tenantSlug: string,
  providerId: string,
): GatewayProvider["provider_kind"] | undefined {
  const direct = queryClient.getQueryData<GatewayProvider>(
    modelGatewayKeys.provider(tenantSlug, providerId),
  );
  if (direct) return direct.provider_kind;
  for (const [, data] of queryClient.getQueriesData<
    GatewayProvider[] | { items?: GatewayProvider[] }
  >({ queryKey: modelGatewayKeys.providers(tenantSlug) })) {
    const list = Array.isArray(data) ? data : data?.items;
    const match = list?.find((item) => item.id === providerId);
    if (match) return match.provider_kind;
  }
  return undefined;
}

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway/$providerId")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(PROVIDER_TABS, raw.tab),
  })),
  loaderDeps: ({ search }) => ({ tab: search.tab }),
  loader: ({ context, params, deps, abortController }) => {
    const { queryClient } = context;
    const { tenantSlug, providerId } = params;
    const providerOpts = gatewayProviderQuery(tenantSlug, providerId);
    const wantsAccountsTab = deps.tab === undefined || deps.tab === "accounts";
    const cachedKind = wantsAccountsTab
      ? findCachedProviderKind(queryClient, tenantSlug, providerId)
      : undefined;
    if (wantsAccountsTab && cachedKind === "native") {
      void queryClient.prefetchQuery(globalRouteHealthQuery(tenantSlug));
    }
    const providerPrefetch = queryClient.prefetchQuery(providerOpts);
    void queryClient.prefetchQuery(modelSyncQuery(tenantSlug, providerId));
    void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
    if (deps.tab === "models") {
      void queryClient.prefetchQuery(catalogEntriesQuery(tenantSlug, providerId));
    } else if (wantsAccountsTab) {
      void queryClient.prefetchQuery(gatewayAccountsQuery(tenantSlug, providerId));
      if (cachedKind !== "native") {
        void providerPrefetch.then(() => {
          if (abortController?.signal.aborted) return;
          const resolved = queryClient.getQueryData(providerOpts.queryKey);
          if (resolved?.provider_kind === "native") {
            void queryClient.prefetchQuery(globalRouteHealthQuery(tenantSlug));
          }
        });
      }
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
