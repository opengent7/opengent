import { SearchIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { Kbd } from "~/components/ui/kbd";
import { SidebarTrigger } from "~/components/ui/sidebar";
import { LocaleThemeToggles } from "~/features/shell/components/LocaleThemeToggles";
import { NotificationsMenu } from "~/features/notifications/components/NotificationsMenu";
import { TenantSwitcher } from "~/features/shell/components/TenantSwitcher";
import { UserMenu } from "~/features/shell/components/UserMenu";
import { useShellStore } from "~/features/shell/store";

/** 顶栏：租户切换、命令面板、语言与主题、通知、用户菜单（AGENTS.md §4.3）。平台区的区分标识在侧边栏顶部。 */
export function TopBar() {
  const { t } = useTranslation("shell");
  const openCommand = useShellStore((s) => s.setCommandOpen);
  return (
    <header className="sticky top-0 z-10 flex h-14 shrink-0 items-center gap-2 border-b bg-background/80 px-4 backdrop-blur-md">
      <SidebarTrigger aria-label={t("sidebar.toggle")} />
      <TenantSwitcher />
      <div className="flex-1" />
      <Button
        variant="outline"
        className="w-8 justify-center px-0 font-normal text-muted-foreground shadow-none sm:w-48 sm:justify-start sm:px-3 lg:w-64"
        onClick={() => openCommand(true)}
      >
        <SearchIcon />
        <span className="sr-only sm:not-sr-only sm:flex-1 sm:text-left">{t("command.open")}</span>
        <Kbd className="hidden sm:inline-flex">⌘K</Kbd>
      </Button>
      <LocaleThemeToggles />
      <NotificationsMenu />
      <UserMenu />
    </header>
  );
}
