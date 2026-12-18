import type { QueryClient } from "@tanstack/react-query";
import { createRouter } from "@tanstack/react-router";

import { setCurrentTenant } from "~/api/client";
import { setCurrentTimeZone } from "~/lib/format";
import { routeTree } from "~/routeTree.gen";

export type RouterContext = { queryClient: QueryClient };

export function createAppRouter(queryClient: QueryClient) {
  const router = createRouter({
    routeTree,
    basepath: "/admin",
    context: { queryClient },
    defaultPreload: "intent",
    defaultRemountDeps: ({ params }) => params,
    scrollRestoration: true,
  });

  const syncScopeFromMatches = () => {
    const matches = router.state.matches;
    const appMatch = matches.find((m) => m.routeId === "/_app");
    const me = (appMatch?.context as { me?: { user: { timezone?: string } } } | undefined)?.me;
    const tenantMatch = matches.find((m) => m.routeId === "/_app/t/$tenantSlug");
    const tenant = (
      tenantMatch?.context as { tenant?: { slug: string; default_timezone?: string } } | undefined
    )?.tenant;
    if (tenant) {
      setCurrentTenant(tenant.slug);
      setCurrentTimeZone(me?.user.timezone, tenant.default_timezone);
    } else {
      setCurrentTenant(undefined);
      if (me) setCurrentTimeZone(me.user.timezone);
    }
  };
  router.subscribe("onBeforeRouteMount", syncScopeFromMatches);
  router.subscribe("onResolved", syncScopeFromMatches);

  return router;
}

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof createAppRouter>;
  }
}
