import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { LayersIcon, SearchIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { backoffPollInterval } from "~/api/polling";
import { Button, buttonVariants } from "~/components/ui/button";
import { Kbd } from "~/components/ui/kbd";
import { SidebarTrigger } from "~/components/ui/sidebar";
import { Tooltip, TooltipContent, TooltipTrigger } from "~/components/ui/tooltip";
import { can } from "~/features/access/permissions";
import { dashboardInstanceStatsQuery } from "~/features/dashboard/api";
import { isTransitional } from "~/features/instances/actions";
import { NotificationsMenu } from "~/features/notifications/components/NotificationsMenu";
import { LocaleThemeToggles } from "~/features/shell/components/LocaleThemeToggles";
import { TenantSwitcher } from "~/features/shell/components/TenantSwitcher";
import { UserMenu } from "~/features/shell/components/UserMenu";
import { useCurrentAccess, useIsPlatformArea } from "~/features/shell/context";
import { useShellStore } from "~/features/shell/store";
import { cn } from "~/lib/utils";

const IS_MAC =
  typeof navigator !== "undefined" &&
  /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent);
const COMMAND_SHORTCUT = IS_MAC ? "⌘K" : "Ctrl K";

function RunningInstancesCapsule() {
  const { t } = useTranslation("shell");
  const access = useCurrentAccess();
  const platform = useIsPlatformArea();
  const enabled = Boolean(!platform && access && can(access, "instances.view"));
  const tenantSlug = access?.tenant.slug ?? "";
  const stats = useQuery({
    ...dashboardInstanceStatsQuery(tenantSlug),
    enabled: enabled && Boolean(tenantSlug),
    staleTime: 60_000,
    refetchInterval: (q) =>
      backoffPollInterval(
        Object.entries(q.state.data?.by_state ?? {}).some(
          ([state, count]) => count > 0 && isTransitional(state as never),
        )
          ? 15_000
          : false,
        q,
      ),
    retry: false,
  });

  if (!enabled || !stats.data) return null;
  const byState = stats.data.by_state ?? {};
  const running = byState.running ?? 0;
  const hibernated = byState.hibernated ?? 0;
  const stopped = byState.stopped ?? 0;
  const total = stats.data.total ?? 0;

  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Link
            to="/t/$tenantSlug/instances"
            params={{ tenantSlug }}
            search={running > 0 ? { state: ["running"] } : {}}
            className={cn(
              buttonVariants({ variant: "outline", size: "sm" }),
              "hidden h-8 gap-1.5 px-2.5 text-xs font-normal text-muted-foreground shadow-none hover:text-foreground sm:inline-flex",
            )}
          />
        }
      >
        <LayersIcon className="size-3.5 shrink-0" aria-hidden="true" />
        <span className="tabular-nums">{t("topBar.runningSummary", { running, total })}</span>
      </TooltipTrigger>
      <TooltipContent side="bottom">
        {t("topBar.runningTooltip", { running, hibernated, stopped, total })}
      </TooltipContent>
    </Tooltip>
  );
}

export function TopBar() {
  const { t } = useTranslation("shell");
  const openCommand = useShellStore((s) => s.setCommandOpen);
  return (
    <header className="sticky top-0 z-10 flex h-14 min-w-0 shrink-0 items-center gap-1.5 border-b bg-background px-3 sm:gap-2 sm:px-4">
      <SidebarTrigger />
      <TenantSwitcher />
      <div className="min-w-0 flex-1" />
      <RunningInstancesCapsule />
      <Button
        variant="outline"
        className="w-8 justify-center px-0 font-normal text-muted-foreground shadow-none lg:w-56 lg:justify-start lg:px-3 xl:w-64"
        onClick={() => openCommand(true)}
      >
        <SearchIcon />
        <span className="sr-only lg:not-sr-only lg:flex-1 lg:text-left">{t("command.open")}</span>
        <Kbd className="hidden lg:inline-flex">{COMMAND_SHORTCUT}</Kbd>
      </Button>
      <LocaleThemeToggles />
      <NotificationsMenu />
      <UserMenu />
    </header>
  );
}
