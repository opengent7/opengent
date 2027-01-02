import type { QueryClient } from "@tanstack/react-query";
import { createRouter } from "@tanstack/react-router";
import { type ComponentType, createElement } from "react";

import { setCurrentTenant } from "~/api/client";
import { setQueryClientActiveTenant } from "~/api/queryClient";
import { useShellStore } from "~/features/shell/store";
import { tenantKeys } from "~/features/tenants/api";
import { setCurrentTimeZone } from "~/lib/format";
import { setupWindowScrollRestoration } from "~/lib/scrollRestoration";
import { routeTree } from "~/routeTree.gen";

export type RouterContext = { queryClient: QueryClient };

export type TenantScope = { id: string; slug: string };

type LazyRouteComponentLike = ComponentType<Record<string, unknown>> & {
  preload?: () => Promise<void> | undefined;
};

const LAZY_COMPONENT_KEYS = [
  "component",
  "pendingComponent",
  "errorComponent",
  "notFoundComponent",
] as const;

const wrappedLazyComponents = new WeakSet<object>();

export function wrapOfflineSafeLazyComponent<T extends LazyRouteComponentLike>(orig: T): T {
  if (wrappedLazyComponents.has(orig) || typeof orig.preload !== "function") {
    return orig;
  }
  const wrapped = function OfflineSafeLazy(props: Record<string, unknown>) {
    if (
      typeof orig.preload === "function" &&
      typeof navigator !== "undefined" &&
      navigator.onLine === false
    ) {
      throw new TypeError("Network offline");
    }
    return createElement(orig, props);
  } as unknown as T;

  wrapped.preload = () => {
    const origPreload = orig.preload;
    if (typeof origPreload !== "function") {
      wrapped.preload = undefined;
      return undefined;
    }
    if (typeof navigator !== "undefined" && navigator.onLine === false) {
      return Promise.reject(new TypeError("Network offline"));
    }
    return Promise.resolve(origPreload()).then(() => {
      if (typeof orig.preload !== "function") {
        wrapped.preload = undefined;
        return;
      }
      if (typeof navigator !== "undefined" && navigator.onLine === false) {
        throw new TypeError("Network offline");
      }
    });
  };

  wrappedLazyComponents.add(orig);
  wrappedLazyComponents.add(wrapped);
  return wrapped;
}

function guardOfflineLazyRouteComponents(
  routesById: Record<string, { options: Record<string, unknown> }>,
) {
  for (const route of Object.values(routesById)) {
    const options = route?.options;
    if (!options) continue;
    for (const key of LAZY_COMPONENT_KEYS) {
      const candidate = options[key];
      if (
        typeof candidate === "function" &&
        typeof (candidate as LazyRouteComponentLike).preload === "function"
      ) {
        options[key] = wrapOfflineSafeLazyComponent(candidate as LazyRouteComponentLike);
      }
    }
  }
  if (typeof navigator === "undefined" || navigator.onLine !== false) {
    const rootError = routesById.__root__?.options.errorComponent as
      | LazyRouteComponentLike
      | undefined;
    if (typeof rootError?.preload === "function") {
      void Promise.resolve(rootError.preload()).catch(() => undefined);
    }
  }
}

function evictOtherInactiveTenantCaches(
  queryClient: Pick<QueryClient, "removeQueries">,
  next: TenantScope | null,
): void {
  queryClient.removeQueries({
    queryKey: tenantKeys.root,
    type: "inactive",
    predicate: (query) => {
      const scopeKey = query.queryKey[1];
      if (typeof scopeKey !== "string" || scopeKey.length === 0) return false;
      return scopeKey !== next?.slug && scopeKey !== next?.id;
    },
  });
}

export function evictPreviousTenantCache(
  queryClient: Pick<QueryClient, "removeQueries">,
  prev: TenantScope | null,
  next: TenantScope | null,
  options?: { type?: "active" | "inactive" | "all" },
): boolean {
  if (!prev) return false;
  if (next && prev.slug === next.slug && prev.id === next.id) return false;
  const type = options?.type ?? "inactive";
  if (prev.slug && prev.slug !== next?.slug && prev.slug !== next?.id) {
    queryClient.removeQueries({ queryKey: tenantKeys.all(prev.slug), type });
  }
  if (prev.id && prev.id !== next?.id && prev.id !== next?.slug) {
    queryClient.removeQueries({ queryKey: tenantKeys.all(prev.id), type });
  }
  evictOtherInactiveTenantCaches(queryClient, next);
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

  guardOfflineLazyRouteComponents(
    router.routesById as unknown as Record<string, { options: Record<string, unknown> }>,
  );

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
    } else if (!activeTenant && nextScope) {
      evictOtherInactiveTenantCaches(queryClient, nextScope);
    }
    activeTenant = nextScope;
  };

  const flushPendingTenantEvictions = () => {
    if (pendingEvictions.length === 0) return;
    while (pendingEvictions.length > 0) {
      const prev = pendingEvictions.shift()!;
      evictPreviousTenantCache(queryClient, prev, activeTenant, { type: "inactive" });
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
