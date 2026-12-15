import { QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { useEffect, useState } from "react";

import { api, setSessionChangedHandler, setSessionExpiredHandler } from "~/api/client";
import { createQueryClient } from "~/api/queryClient";
import { Toaster } from "~/components/ui/toast";
import { TooltipProvider } from "~/components/ui/tooltip";
import { subscribeAuthEvents } from "~/features/auth/crossTab";
import {
  advanceSessionEpoch,
  isSigningIn,
  isSigningOut,
  setSessionCacheClearer,
} from "~/features/auth/session";
import { abortActiveOperationPollers } from "~/features/instances/useInstanceAction";
import { useShellStore } from "~/features/shell/store";
import { createAppRouter } from "~/router";
import { ThemeProvider } from "~/theme/ThemeProvider";

type SessionExpiredRouter = {
  state: {
    location: { href: string; pathname: string };
    matches: ReadonlyArray<{ routeId: string }>;
  };
  navigate: (opts: {
    to: "/login";
    search: { redirect: string };
    replace: true;
    ignoreBlocker: true;
  }) => Promise<unknown>;
};

/**
 * 构造会话过期回调：无论当前位于受保护路由还是公开/独立登录页（如 /native-login），
 * 都立即推进会话版本并清理本地缓存/导航历史/轮询；仅在 /_app 路由内才强制重定向至 /login。
 */
export function createSessionExpiredHandler(
  router: SessionExpiredRouter,
  queryClient: { clear: () => void },
): () => void {
  let handlingRedirect = false;
  return () => {
    if (isSigningOut() || handlingRedirect) return;
    // advanceSessionEpoch 与登录取消序列解耦：即使登录进行中也推进缓存代数并清缓存，不误中止当前登录。
    advanceSessionEpoch();
    abortActiveOperationPollers();
    useShellStore.getState().clearNavigationHistory();
    queryClient.clear();
    if (isSigningIn()) return;

    const { href, pathname } = router.state.location;
    const inApp = router.state.matches.some((m) => m.routeId === "/_app");
    if (!inApp || pathname === "/login") return;
    handlingRedirect = true;
    void router
      .navigate({
        to: "/login",
        search: { redirect: href },
        replace: true,
        ignoreBlocker: true,
      })
      .finally(() => {
        if (router.state.location.pathname === "/login") {
          queryClient.clear();
        }
        handlingRedirect = false;
      });
  };
}

/** 跨标签页身份变更或 409 SESSION_CHANGED：立即清缓存/内存令牌并整页重载以同步新身份。 */
export function createSessionChangedHandler(
  queryClient: { clear: () => void },
  reload: () => void = () => window.location.reload(),
): () => void {
  let triggered = false;
  return () => {
    if (triggered) return;
    triggered = true;
    advanceSessionEpoch();
    api.session.accessToken = undefined;
    api.session.invalidateSession?.();
    abortActiveOperationPollers();
    useShellStore.getState().clearNavigationHistory();
    queryClient.clear();
    reload();
  };
}

export function App() {
  const [queryClient] = useState(createQueryClient);
  const [router] = useState(() => createAppRouter(queryClient));

  useEffect(() => {
    const onSessionChanged = createSessionChangedHandler(queryClient);
    setSessionCacheClearer(() => queryClient.clear());
    setSessionExpiredHandler(createSessionExpiredHandler(router, queryClient));
    setSessionChangedHandler(onSessionChanged);
    const unsubscribe = subscribeAuthEvents(() => {
      onSessionChanged();
    });
    return () => {
      unsubscribe();
      setSessionChangedHandler(undefined);
      setSessionExpiredHandler(undefined);
      setSessionCacheClearer(undefined);
    };
  }, [queryClient, router]);

  return (
    <ThemeProvider>
      <QueryClientProvider client={queryClient}>
        <TooltipProvider>
          <Toaster>
            <RouterProvider router={router} />
          </Toaster>
        </TooltipProvider>
      </QueryClientProvider>
    </ThemeProvider>
  );
}
