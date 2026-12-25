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

export function createSessionExpiredHandler(
  router: SessionExpiredRouter,
  queryClient: { clear: () => void },
): () => void {
  let handlingRedirect = false;
  return () => {
    if (isSigningOut() || handlingRedirect) return;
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

export function createSessionChangedHandler(
  queryClient: { clear: () => void },
  reload: () => void = () => window.location.reload(),
  signal?: AbortSignal,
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
    if (typeof document !== "undefined" && document.hidden) {
      const onVisible = () => {
        if (document.hidden) return;
        document.removeEventListener("visibilitychange", onVisible);
        reload();
      };
      document.addEventListener("visibilitychange", onVisible, signal ? { signal } : undefined);
      return;
    }
    reload();
  };
}

export function App() {
  const [queryClient] = useState(createQueryClient);
  const [router] = useState(() => createAppRouter(queryClient));

  useEffect(() => {
    const ac = new AbortController();
    const onSessionChanged = createSessionChangedHandler(queryClient, undefined, ac.signal);
    setSessionCacheClearer(() => queryClient.clear());
    setSessionExpiredHandler(createSessionExpiredHandler(router, queryClient));
    setSessionChangedHandler(onSessionChanged);
    const unsubscribe = subscribeAuthEvents(() => {
      onSessionChanged();
    });
    return () => {
      ac.abort();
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
