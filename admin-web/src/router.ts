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

  // 在已提交匹配挂载前（onBeforeRouteMount）及导航完成时同步全局租户与时区，
  // 既防止预加载/被取消的慢 beforeLoad 污染全局状态，又确保子组件首次渲染发起 useQuery 前租户头已更新。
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
