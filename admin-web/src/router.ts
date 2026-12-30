import type { QueryClient } from "@tanstack/react-query";
import { createRouter } from "@tanstack/react-router";

import { setCurrentTenant } from "~/api/client";
import { setQueryClientActiveTenant } from "~/api/queryClient";
import { useShellStore } from "~/features/shell/store";
import { tenantKeys } from "~/features/tenants/api";
import { setCurrentTimeZone } from "~/lib/format";
import { setupWindowScrollRestoration } from "~/lib/scrollRestoration";
import { routeTree } from "~/routeTree.gen";

export type RouterContext = { queryClient: QueryClient };

export type TenantScope = { id: string; slug: string };

export function evictPreviousTenantCache(
  queryClient: Pick<QueryClient, "removeQueries">,
  prev: TenantScope | null,
  next: TenantScope | null,
  options?: { type?: "active" | "inactive" | "all" },
): boolean {
  if (!prev) return false;
  if (next && prev.slug === next.slug && prev.id === next.id) return false;
  const typeOpt = options?.type ? { type: options.type } : {};
  if (prev.slug && prev.slug !== next?.slug && prev.slug !== next?.id) {
    queryClient.removeQueries({ queryKey: tenantKeys.all(prev.slug), ...typeOpt });
  }
  if (prev.id && prev.id !== next?.id && prev.id !== next?.slug) {
    queryClient.removeQueries({ queryKey: tenantKeys.all(prev.id), ...typeOpt });
  }
  return true;
}

export function createAppRouter(queryClient: QueryClient) {
  const router = createRouter({
    routeTree,
    basepath: "/admin",
    context: { queryClient },
    defaultPreload: "intent",
    defaultPreloadDelay: 150,
    defaultRemountDeps: ({ params }) => params,
    scrollRestoration: false,
  });

  setupWindowScrollRestoration(router);

  let activeTenant: TenantScope | null = null;
  const pendingEvictions: TenantScope[] = [];

  const getTenantFromMatches = () => {
    const matches = router.state.matches;
    const appMatch = matches.find((m) => m.routeId === "/_app");
    const me = (appMatch?.context as { me?: { user: { timezone?: string } } } | undefined)?.me;
    const tenantMatch = matches.find((m) => m.routeId === "/_app/t/$tenantSlug");
    const tenant = (
      tenantMatch?.context as
        | { tenant?: { id: string; slug: string; default_timezone?: string } }
        | undefined
    )?.tenant;
    return { me, tenant };
  };

  const syncScopeFromMatches = () => {
    const { me, tenant } = getTenantFromMatches();
    if (tenant) {
      setCurrentTenant(tenant.slug);
      setQueryClientActiveTenant(queryClient, { id: tenant.id, slug: tenant.slug });
      setCurrentTimeZone(me?.user.timezone, tenant.default_timezone);
    } else {
      setCurrentTenant(undefined);
      setQueryClientActiveTenant(queryClient, null);
      if (me) setCurrentTimeZone(me.user.timezone);
    }
  };

  const handleResolved = () => {
    syncScopeFromMatches();
    const { tenant } = getTenantFromMatches();
    const nextScope: TenantScope | null = tenant ? { id: tenant.id, slug: tenant.slug } : null;
    if (
      activeTenant &&
      (!nextScope || activeTenant.slug !== nextScope.slug || activeTenant.id !== nextScope.id)
    ) {
      evictPreviousTenantCache(queryClient, activeTenant, nextScope, { type: "inactive" });
      pendingEvictions.push(activeTenant);
      if (nextScope) {
        useShellStore.getState().pruneTenantListSearches(nextScope.slug);
      }
    }
    activeTenant = nextScope;
  };

  const flushPendingTenantEvictions = () => {
    if (pendingEvictions.length === 0) return;
    while (pendingEvictions.length > 0) {
      const prev = pendingEvictions.shift()!;
      evictPreviousTenantCache(queryClient, prev, activeTenant);
    }
  };

  router.subscribe("onBeforeRouteMount", syncScopeFromMatches);
  router.subscribe("onResolved", handleResolved);
  router.subscribe("onRendered", flushPendingTenantEvictions);

  return router;
}

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof createAppRouter>;
  }
}
