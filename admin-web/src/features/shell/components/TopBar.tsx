import { SearchIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { Kbd } from "~/components/ui/kbd";
import { SidebarTrigger } from "~/components/ui/sidebar";
import { LocaleThemeToggles } from "~/features/shell/components/LocaleThemeToggles";
import { NotificationsMenu } from "~/features/notifications/components/NotificationsMenu";
import { TenantSwitcher } from "~/features/shell/components/TenantSwitcher";
import { UserMenu } from "~/features/shell/components/UserMenu";
import { useShellStore } from "~/features/shell/store";

const IS_MAC =
  typeof navigator !== "undefined" &&
  /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent);
const COMMAND_SHORTCUT = IS_MAC ? "⌘K" : "Ctrl K";

export function TopBar() {
  const { t } = useTranslation("shell");
  const openCommand = useShellStore((s) => s.setCommandOpen);
  return (
    <header className="sticky top-0 z-10 flex h-14 min-w-0 shrink-0 items-center gap-1.5 border-b bg-background/80 px-3 backdrop-blur-md sm:gap-2 sm:px-4">
      <SidebarTrigger />
      <TenantSwitcher />
      <div className="min-w-0 flex-1" />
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
