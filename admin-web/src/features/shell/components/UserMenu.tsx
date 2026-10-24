import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { BotIcon, Clock3Icon, KeyIcon, KeyRoundIcon, LogOutIcon, PaletteIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Avatar, AvatarFallback } from "~/components/ui/avatar";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { signOut } from "~/features/auth/session";
import { TimeZoneDialog } from "~/features/shell/components/TimeZoneDialog";
import { useMe } from "~/features/shell/context";
import { useShellStore } from "~/features/shell/store";
import { initials } from "~/lib/format";

/** 用户菜单：账号信息、外观设置、API Token、修改密码、退出登录。 */
export function UserMenu() {
  const { t } = useTranslation(["shell", "common"]);
  const me = useMe();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const openAppearance = useShellStore((s) => s.setAppearanceOpen);
  const [timeZoneOpen, setTimeZoneOpen] = useState(false);

  const onSignOut = async () => {
    await signOut().catch(() => undefined);
    queryClient.clear();
    await navigate({ to: "/login" });
  };

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger
          render={
            <Button
              variant="ghost"
              size="icon-lg"
              className="rounded-full"
              aria-label={t("shell:userMenu.open")}
            />
          }
        >
          <Avatar className="size-7">
            <AvatarFallback>{initials(me.user.name, me.user.email)}</AvatarFallback>
          </Avatar>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-60">
          <DropdownMenuGroup>
            <DropdownMenuLabel className="flex flex-col gap-0.5">
              <span className="truncate font-medium text-foreground">{me.user.name}</span>
              <span className="truncate font-normal">{me.user.email}</span>
              {me.user.is_super_admin ? (
                <span className="font-normal">{t("shell:roles.super_admin")}</span>
              ) : null}
            </DropdownMenuLabel>
          </DropdownMenuGroup>
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            <DropdownMenuItem onClick={() => openAppearance(true)}>
              <PaletteIcon />
              {t("shell:userMenu.appearance")}
            </DropdownMenuItem>
            <DropdownMenuItem onClick={() => setTimeZoneOpen(true)}>
              <Clock3Icon />
              {t("shell:userMenu.timeZone")}
            </DropdownMenuItem>
            <DropdownMenuItem onClick={() => void navigate({ to: "/account/api-tokens" })}>
              <KeyIcon />
              {t("shell:userMenu.apiTokens")}
            </DropdownMenuItem>
            <DropdownMenuItem onClick={() => void navigate({ to: "/account/model-keys" })}>
              <BotIcon />
              {t("shell:userMenu.modelKeys")}
            </DropdownMenuItem>
            <DropdownMenuItem onClick={() => void navigate({ to: "/change-password" })}>
              <KeyRoundIcon />
              {t("shell:userMenu.changePassword")}
            </DropdownMenuItem>
          </DropdownMenuGroup>
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            <DropdownMenuItem onClick={() => void onSignOut()}>
              <LogOutIcon />
              {t("common:actions.signOut")}
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      {timeZoneOpen ? <TimeZoneDialog open={timeZoneOpen} onOpenChange={setTimeZoneOpen} /> : null}
    </>
  );
}
