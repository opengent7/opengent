import { Outlet, useLocation, useRouterState } from "@tanstack/react-router";
import { lazy, Suspense, useEffect } from "react";
import { useTranslation } from "react-i18next";

import { SidebarInset, SidebarProvider } from "~/components/ui/sidebar";
import { toast } from "~/components/ui/toast";
import { TooltipProvider } from "~/components/ui/tooltip";
import { AppSidebar } from "~/features/shell/components/AppSidebar";
import { SectionTabs } from "~/features/shell/components/SectionTabs";
import { TenantViewBanner } from "~/features/shell/components/TenantViewBanner";
import { TopBar } from "~/features/shell/components/TopBar";
import { useMe } from "~/features/shell/context";
import { useShellStore } from "~/features/shell/store";
import { usePreferenceSync } from "~/features/shell/usePreferenceSync";

const LazyCommandMenu = lazy(() =>
  import("~/features/shell/components/CommandMenu").then((m) => ({ default: m.CommandMenu })),
);
const LazyProfileDialog = lazy(() =>
  import("~/features/shell/components/ProfileDialog").then((m) => ({ default: m.ProfileDialog })),
);
const LazyTimeZoneDialog = lazy(() =>
  import("~/features/shell/components/TimeZoneDialog").then((m) => ({ default: m.TimeZoneDialog })),
);

function readSidebarDefaultOpen(): boolean {
  if (typeof document === "undefined") return true;
  const match = document.cookie.match(/(?:^|;\s*)sidebar_state=(true|false)(?:;|$)/);
  return match ? match[1] === "true" : true;
}

function NavigationProgress() {
  const me = useMe();
  const { t } = useTranslation("common");
  const { pathname, searchStr } = useLocation({
    select: ({ pathname, searchStr }) => ({ pathname, searchStr }),
    structuralSharing: true,
  });
  const isPending = useRouterState({ select: (s) => s.status === "pending" });

  useEffect(() => {
    const store = useShellStore.getState();
    store.setActiveUserId(me.user.id);
    const search = searchStr ?? "";
    store.recordListSearch(pathname, search);
    const full = `${pathname}${search}`;
    if (pathname.startsWith("/t/")) {
      store.setLastConsolePath(full);
    } else if (pathname === "/platform" || pathname.startsWith("/platform/")) {
      store.setLastConsolePath(full);
      store.setLastPlatformPath(full);
    }
  }, [me.user.id, pathname, searchStr]);

  return isPending ? (
    <div
      role="progressbar"
      aria-label={t("status.loading")}
      className="pointer-events-none absolute inset-x-0 top-14 z-20 h-0.5 bg-primary/60"
    />
  ) : null;
}

export function AppShell() {
  usePreferenceSync();
  const { t } = useTranslation("common");
  const commandOpen = useShellStore((s) => s.commandOpen);
  const commandLoaded = useShellStore((s) => s.commandLoaded);
  const setCommandOpen = useShellStore((s) => s.setCommandOpen);
  const profileOpen = useShellStore((s) => s.profileOpen);
  const setProfileOpen = useShellStore((s) => s.setProfileOpen);
  const timeZoneOpen = useShellStore((s) => s.timeZoneOpen);
  const setTimeZoneOpen = useShellStore((s) => s.setTimeZoneOpen);
  const permissionDeniedNotice = useShellStore((s) => s.permissionDeniedNotice);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() === "k" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        setCommandOpen(!useShellStore.getState().commandOpen);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [setCommandOpen]);

  useEffect(() => {
    if (permissionDeniedNotice > 0) {
      toast.add({ type: "warning", title: t("errors.permissionRedirect") });
      useShellStore.getState().clearPermissionDenied();
    }
  }, [permissionDeniedNotice, t]);

  return (
    <TooltipProvider>
      <SidebarProvider defaultOpen={readSidebarDefaultOpen()}>
        <AppSidebar />
        <SidebarInset>
          <div className="relative flex min-w-0 flex-1 flex-col">
            <TopBar />
            <NavigationProgress />
            <TenantViewBanner />
            <div className="@container flex w-full min-w-0 flex-1 flex-col gap-6 px-4 py-6 sm:px-6 lg:px-8">
              <SectionTabs />
              <Outlet />
            </div>
          </div>
        </SidebarInset>
        {commandOpen || commandLoaded ? (
          <Suspense fallback={null}>
            <LazyCommandMenu listenShortcut={false} />
          </Suspense>
        ) : null}
        {profileOpen ? (
          <Suspense fallback={null}>
            <LazyProfileDialog open={profileOpen} onOpenChange={setProfileOpen} />
          </Suspense>
        ) : null}
        {timeZoneOpen ? (
          <Suspense fallback={null}>
            <LazyTimeZoneDialog open={timeZoneOpen} onOpenChange={setTimeZoneOpen} />
          </Suspense>
        ) : null}
      </SidebarProvider>
    </TooltipProvider>
  );
}
