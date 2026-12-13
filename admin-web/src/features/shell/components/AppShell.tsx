import { Outlet, useLocation, useRouterState } from "@tanstack/react-router";
import { useEffect } from "react";
import { useTranslation } from "react-i18next";

import { SidebarInset, SidebarProvider } from "~/components/ui/sidebar";
import { toast } from "~/components/ui/toast";
import { AppSidebar } from "~/features/shell/components/AppSidebar";
import { CommandMenu } from "~/features/shell/components/CommandMenu";
import { ProfileDialog } from "~/features/shell/components/ProfileDialog";
import { SectionTabs } from "~/features/shell/components/SectionTabs";
import { TenantViewBanner } from "~/features/shell/components/TenantViewBanner";
import { TimeZoneDialog } from "~/features/shell/components/TimeZoneDialog";
import { TopBar } from "~/features/shell/components/TopBar";
import { useMe } from "~/features/shell/context";
import { useShellStore } from "~/features/shell/store";
import { usePreferenceSync } from "~/features/shell/usePreferenceSync";

function readSidebarDefaultOpen(): boolean {
  if (typeof document === "undefined") return true;
  const match = document.cookie.match(/(?:^|;\s*)sidebar_state=(true|false)(?:;|$)/);
  return match ? match[1] === "true" : true;
}

export function AppShell() {
  usePreferenceSync();
  const me = useMe();
  const { t } = useTranslation("common");
  const { pathname, searchStr } = useLocation();
  const isPending = useRouterState({ select: (s) => s.status === "pending" });
  const profileOpen = useShellStore((s) => s.profileOpen);
  const setProfileOpen = useShellStore((s) => s.setProfileOpen);
  const timeZoneOpen = useShellStore((s) => s.timeZoneOpen);
  const setTimeZoneOpen = useShellStore((s) => s.setTimeZoneOpen);
  const permissionDeniedNotice = useShellStore((s) => s.permissionDeniedNotice);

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

  useEffect(() => {
    if (permissionDeniedNotice > 0) {
      toast.add({ type: "warning", title: t("errors.permissionRedirect") });
      useShellStore.getState().clearPermissionDenied();
    }
  }, [permissionDeniedNotice, t]);

  return (
    <SidebarProvider defaultOpen={readSidebarDefaultOpen()}>
      <AppSidebar />
      <SidebarInset>
        <TopBar />
        {isPending ? (
          <div
            role="progressbar"
            aria-label={t("status.loading")}
            className="h-0.5 w-full animate-pulse bg-primary"
          />
        ) : null}
        <TenantViewBanner />
        <div className="@container flex w-full min-w-0 flex-1 flex-col gap-6 px-4 py-6 sm:px-6 sm:py-8 lg:px-10">
          <SectionTabs />
          <Outlet />
        </div>
      </SidebarInset>
      <CommandMenu />
      {profileOpen ? <ProfileDialog open={profileOpen} onOpenChange={setProfileOpen} /> : null}
      {timeZoneOpen ? <TimeZoneDialog open={timeZoneOpen} onOpenChange={setTimeZoneOpen} /> : null}
    </SidebarProvider>
  );
}
