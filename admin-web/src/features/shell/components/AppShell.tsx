import { Outlet, useLocation, useRouterState } from "@tanstack/react-router";
import { useEffect } from "react";
import { useTranslation } from "react-i18next";

import { SidebarInset, SidebarProvider } from "~/components/ui/sidebar";
import { AppSidebar } from "~/features/shell/components/AppSidebar";
import { CommandMenu } from "~/features/shell/components/CommandMenu";
import { SectionTabs } from "~/features/shell/components/SectionTabs";
import { TenantViewBanner } from "~/features/shell/components/TenantViewBanner";
import { TopBar } from "~/features/shell/components/TopBar";
import { useShellStore } from "~/features/shell/store";
import { usePreferenceSync } from "~/features/shell/usePreferenceSync";

export function AppShell() {
  usePreferenceSync();
  const { t } = useTranslation("common");
  const { pathname } = useLocation();
  const isPending = useRouterState({ select: (s) => s.status === "pending" });
  useEffect(() => {
    if (
      pathname.startsWith("/t/") ||
      pathname === "/platform" ||
      pathname.startsWith("/platform/")
    ) {
      useShellStore.getState().setLastConsolePath(pathname);
    }
  }, [pathname]);
  return (
    <SidebarProvider>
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
    </SidebarProvider>
  );
}
