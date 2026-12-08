import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  Building2Icon,
  KeyIcon,
  KeyRoundIcon,
  LanguagesIcon,
  LogOutIcon,
  MonitorIcon,
  MoonIcon,
  PlugIcon,
  ShieldCheckIcon,
  ShieldIcon,
  SunIcon,
} from "lucide-react";
import { useEffect } from "react";
import { useTranslation } from "react-i18next";

import {
  Command,
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "~/components/ui/command";
import { can, membershipHasAdminAccess } from "~/features/access/permissions";
import { signOut } from "~/features/auth/session";
import { useCurrentAccess, useIsPlatformArea, useMe } from "~/features/shell/context";
import { navLeaves, PLATFORM_NAV, TENANT_NAV } from "~/features/shell/nav";
import { useShellStore } from "~/features/shell/store";
import { chooseLocale, LOCALES } from "~/i18n";
import { useThemeStore } from "~/stores/theme";

export function CommandMenu() {
  const { t, i18n } = useTranslation(["shell", "nav", "common"]);
  const open = useShellStore((s) => s.commandOpen);
  const setOpen = useShellStore((s) => s.setCommandOpen);
  const me = useMe();
  const access = useCurrentAccess();
  const platform = useIsPlatformArea();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const setMode = useThemeStore((s) => s.setMode);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() === "k" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        setOpen(!useShellStore.getState().commandOpen);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [setOpen]);

  const run = (fn: () => unknown) => {
    setOpen(false);
    void fn();
  };

  const pages = platform
    ? PLATFORM_NAV.flatMap((g) => g.items).map((item) => ({
        key: item.key,
        icon: item.icon,
        go: () => navigate({ to: item.to }),
      }))
    : access
      ? [
          ...navLeaves(TENANT_NAV)
            .filter((item) => !item.action || can(access, item.action))
            .map((item) => ({
              key: item.key,
              icon: item.icon,
              go: () => navigate({ to: item.to, params: { tenantSlug: access.tenant.slug } }),
            })),
          ...(can(access, "model_gateway.manage")
            ? [
                {
                  key: "modelGatewayPolicies",
                  icon: ShieldCheckIcon,
                  go: () =>
                    navigate({
                      to: "/t/$tenantSlug/config/model-gateway-policies",
                      params: { tenantSlug: access.tenant.slug },
                    }),
                },
                {
                  key: "modelGatewayPlugins",
                  icon: PlugIcon,
                  go: () =>
                    navigate({
                      to: "/t/$tenantSlug/config/model-gateway-plugins",
                      params: { tenantSlug: access.tenant.slug },
                    }),
                },
              ]
            : []),
        ]
      : [];

  return (
    <CommandDialog
      open={open}
      onOpenChange={setOpen}
      title={t("shell:command.title")}
      description={t("shell:command.description")}
    >
      <Command label={t("shell:command.title")}>
        <CommandInput placeholder={t("shell:command.placeholder")} />
        <CommandList aria-label={t("shell:command.title")}>
          <CommandEmpty>{t("shell:command.empty")}</CommandEmpty>
          {pages.length > 0 ? (
            <CommandGroup heading={t("shell:command.pages")}>
              {pages.map((p) => (
                <CommandItem
                  key={p.key}
                  value={`page ${t(`nav:items.${p.key}` as never)}`}
                  onSelect={() => run(p.go)}
                >
                  <p.icon />
                  {t(`nav:items.${p.key}` as never)}
                </CommandItem>
              ))}
            </CommandGroup>
          ) : null}
          <CommandGroup heading={t("shell:command.tenants")}>
            {me.user.is_super_admin ? (
              <CommandItem
                value={`tenant ${t("shell:tenantSwitcher.platform")}`}
                onSelect={() => run(() => navigate({ to: "/platform" }))}
              >
                <ShieldIcon />
                {t("shell:tenantSwitcher.platform")}
              </CommandItem>
            ) : null}
            {me.tenants
              .filter(
                (m) =>
                  m.status === "active" && (me.user.is_super_admin || membershipHasAdminAccess(m)),
              )
              .map((m) => (
                <CommandItem
                  key={m.id}
                  value={`tenant ${m.name} ${m.slug}`}
                  onSelect={() =>
                    run(() => navigate({ to: "/t/$tenantSlug", params: { tenantSlug: m.slug } }))
                  }
                >
                  <Building2Icon />
                  {m.name}
                </CommandItem>
              ))}
          </CommandGroup>
          <CommandGroup heading={t("shell:command.preferences")}>
            <CommandItem value="theme light" onSelect={() => run(() => setMode("light"))}>
              <SunIcon />
              {t("shell:theme.light")}
            </CommandItem>
            <CommandItem value="theme dark" onSelect={() => run(() => setMode("dark"))}>
              <MoonIcon />
              {t("shell:theme.dark")}
            </CommandItem>
            <CommandItem value="theme system" onSelect={() => run(() => setMode("system"))}>
              <MonitorIcon />
              {t("shell:theme.system")}
            </CommandItem>
            {LOCALES.filter((l) => l !== i18n.language).map((l) => (
              <CommandItem
                key={l}
                value={`language ${l}`}
                onSelect={() => run(() => chooseLocale(l))}
              >
                <LanguagesIcon />
                {t("shell:language.switchTo", { language: t(`common:locales.${l}`) })}
              </CommandItem>
            ))}
          </CommandGroup>
          <CommandGroup heading={t("shell:command.account")}>
            <CommandItem
              value="account model keys api key"
              onSelect={() => run(() => navigate({ to: "/account/model-keys" }))}
            >
              <KeyIcon />
              {t("shell:userMenu.modelKeys")}
            </CommandItem>
            <CommandItem
              value="account password"
              onSelect={() => run(() => navigate({ to: "/change-password" }))}
            >
              <KeyRoundIcon />
              {t("shell:userMenu.changePassword")}
            </CommandItem>
            <CommandItem
              value="account sign out"
              onSelect={() =>
                run(async () => {
                  await signOut().catch(() => undefined);
                  queryClient.clear();
                  await navigate({ to: "/login" });
                })
              }
            >
              <LogOutIcon />
              {t("common:actions.signOut")}
            </CommandItem>
          </CommandGroup>
        </CommandList>
      </Command>
    </CommandDialog>
  );
}
