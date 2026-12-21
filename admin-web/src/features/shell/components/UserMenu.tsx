import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  BarChart3Icon,
  BotIcon,
  Clock3Icon,
  KeyIcon,
  KeyRoundIcon,
  LogOutIcon,
  MonitorSmartphoneIcon,
  UserPenIcon,
} from "~/components/icons";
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
import { signOutAndRedirect } from "~/features/auth/session";
import { useMe } from "~/features/shell/context";
import { useShellStore } from "~/features/shell/store";
import { initials } from "~/lib/format";

export function UserMenu() {
  const { t } = useTranslation(["shell", "common"]);
  const me = useMe();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const setProfileOpen = useShellStore((s) => s.setProfileOpen);
  const setTimeZoneOpen = useShellStore((s) => s.setTimeZoneOpen);

  const onSignOut = () => signOutAndRedirect(queryClient, navigate);

  return (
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
          <DropdownMenuItem onClick={() => setProfileOpen(true)}>
            <UserPenIcon />
            {t("shell:userMenu.profile")}
          </DropdownMenuItem>
          <DropdownMenuItem onClick={() => setTimeZoneOpen(true)}>
            <Clock3Icon />
            {t("shell:userMenu.timeZone")}
          </DropdownMenuItem>
          <DropdownMenuItem render={<Link to="/account/api-tokens" preload={false} />}>
            <KeyIcon />
            {t("shell:userMenu.apiTokens")}
          </DropdownMenuItem>
          <DropdownMenuItem render={<Link to="/account/model-keys" preload={false} />}>
            <BotIcon />
            {t("shell:userMenu.modelKeys")}
          </DropdownMenuItem>
          <DropdownMenuItem render={<Link to="/account/llm-usage" preload={false} />}>
            <BarChart3Icon />
            {t("shell:userMenu.myLlmUsage")}
          </DropdownMenuItem>
          <DropdownMenuItem render={<Link to="/account/sessions" preload={false} />}>
            <MonitorSmartphoneIcon />
            {t("shell:userMenu.sessions")}
          </DropdownMenuItem>
          <DropdownMenuItem render={<Link to="/account/password" preload={false} />}>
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
  );
}
