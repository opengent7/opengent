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
import {
  PROVIDER_TABS,
  shouldPrefetchProviderModelSync,
  tabMayResolveToModels,
} from "~/features/model-gateway/search";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

function findCachedProvider(
  queryClient: QueryClient,
  tenantSlug: string,
  providerId: string,
): GatewayProvider | undefined {
  const direct = queryClient.getQueryData<GatewayProvider>(
    modelGatewayKeys.provider(tenantSlug, providerId),
  );
  if (direct) return direct;
  for (const [, data] of queryClient.getQueriesData<
    GatewayProvider[] | { items?: GatewayProvider[] }
  >({ queryKey: modelGatewayKeys.providers(tenantSlug) })) {
    const list = Array.isArray(data) ? data : data?.items;
    const match = list?.find((item) => item.id === providerId);
    if (match) return match;
  }
  return undefined;
}

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway/$providerId")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(PROVIDER_TABS, raw.tab),
  })),
  preloadStaleTime: 0,
  loaderDeps: ({ search }) => ({ tab: search.tab }),
  loader: ({ context, params, deps, abortController, preload }) => {
    if (preload) return;
    const { queryClient } = context;
    const { tenantSlug, providerId } = params;
    const providerOpts = gatewayProviderQuery(tenantSlug, providerId);
    const wantsAccountsTab = deps.tab === undefined || deps.tab === "accounts";
    const cachedProvider = findCachedProvider(queryClient, tenantSlug, providerId);
    const cachedKind = wantsAccountsTab ? cachedProvider?.provider_kind : undefined;
    const cachedHasProjects = (cachedProvider?.allowed_project_ids?.length ?? 0) > 0;
    const mayNeedModelSync = tabMayResolveToModels(deps.tab);
    const cachedWantsModelSync =
      cachedProvider !== undefined && shouldPrefetchProviderModelSync(cachedProvider, deps.tab);
    if (wantsAccountsTab && cachedKind === "native") {
      void queryClient.prefetchQuery(globalRouteHealthQuery(tenantSlug));
    }
    if (cachedHasProjects) {
      void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
    }
    const providerPrefetch = queryClient.prefetchQuery(providerOpts);
    if (cachedWantsModelSync) {
      void queryClient.prefetchQuery(modelSyncQuery(tenantSlug, providerId));
    }
    if (deps.tab === "models") {
      void queryClient.prefetchQuery(catalogEntriesQuery(tenantSlug, providerId));
    } else if (wantsAccountsTab && cachedKind !== "external_connector") {
      void queryClient.prefetchQuery(gatewayAccountsQuery(tenantSlug, providerId));
    }
    if (
      (wantsAccountsTab && cachedKind !== "native") ||
      !cachedHasProjects ||
      (mayNeedModelSync && !cachedWantsModelSync)
    ) {
      void providerPrefetch.then(() => {
        if (abortController?.signal.aborted) return;
        const resolved = queryClient.getQueryData(providerOpts.queryKey);
        if (!resolved) return;
        if (wantsAccountsTab && cachedKind !== "native" && resolved.provider_kind === "native") {
          void queryClient.prefetchQuery(globalRouteHealthQuery(tenantSlug));
        }
        if (!cachedHasProjects && (resolved.allowed_project_ids?.length ?? 0) > 0) {
          void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
        }
        if (
          mayNeedModelSync &&
          !cachedWantsModelSync &&
          shouldPrefetchProviderModelSync(resolved, deps.tab)
        ) {
          void queryClient.prefetchQuery(modelSyncQuery(tenantSlug, providerId));
        }
      });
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
