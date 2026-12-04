import { Outlet, useRouterState } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { SidebarInset, SidebarProvider } from "~/components/ui/sidebar";
import { AppearanceDialog } from "~/features/shell/components/AppearanceDialog";
import { AppSidebar } from "~/features/shell/components/AppSidebar";
import { CommandMenu } from "~/features/shell/components/CommandMenu";
import { SectionTabs } from "~/features/shell/components/SectionTabs";
import { TenantViewBanner } from "~/features/shell/components/TenantViewBanner";
import { TopBar } from "~/features/shell/components/TopBar";
import { usePreferenceSync } from "~/features/shell/usePreferenceSync";

/** 已登录壳层：左侧可折叠侧边栏 + 顶栏 + 内容区（AGENTS.md §4.3）。 */
export function AppShell() {
  usePreferenceSync();
  const { t } = useTranslation("common");
  const isPending = useRouterState({ select: (s) => s.status === "pending" });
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
      <AppearanceDialog />
    </SidebarProvider>
  );
}
