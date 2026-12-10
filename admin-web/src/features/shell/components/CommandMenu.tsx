import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  BarChart3Icon,
  BotIcon,
  Building2Icon,
  KeyIcon,
  KeyRoundIcon,
  LanguagesIcon,
  LogOutIcon,
  MonitorIcon,
  MoonIcon,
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
import {
  useCurrentAccess,
  useCurrentTenant,
  useIsPlatformArea,
  useMe,
} from "~/features/shell/context";
import {
  navLeaves,
  PLATFORM_COMMAND_ALIASES,
  PLATFORM_NAV,
  TENANT_COMMAND_ALIASES,
  TENANT_NAV,
  visibleCommandAliases,
  visibleNav,
} from "~/features/shell/nav";
import { useShellStore } from "~/features/shell/store";
import { tenantQuery } from "~/features/tenants/api";
import { chooseLocale, LOCALES } from "~/i18n";
import { useThemeStore } from "~/stores/theme";

export function CommandMenu() {
  const { t, i18n } = useTranslation(["shell", "nav", "common"]);
  const open = useShellStore((s) => s.commandOpen);
  const setOpen = useShellStore((s) => s.setCommandOpen);
  const me = useMe();
  const access = useCurrentAccess();
  const currentTenant = useCurrentTenant();
  const platform = useIsPlatformArea();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const setMode = useThemeStore((s) => s.setMode);
  const tenantDetail = useQuery({
    ...tenantQuery(access?.tenant.slug ?? ""),
    enabled: Boolean(access),
    initialData: currentTenant ?? undefined,
  });
  const gatewayEnabled = tenantDetail.data?.security_policy.instance_model_gateway ?? true;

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

  const tenantPages = access
    ? [
        ...navLeaves(
          visibleNav(TENANT_NAV, (action) => !action || can(access, action), { gatewayEnabled }),
        ).map((item) => ({
          key: item.key,
          icon: item.icon,
          keywordsKey: undefined as string | undefined,
          go: () => navigate({ to: item.to, params: { tenantSlug: access.tenant.slug } }),
        })),
        ...visibleCommandAliases(
          TENANT_COMMAND_ALIASES,
          (action) => !action || can(access, action),
        ).map((item) => ({
          key: item.key,
          icon: item.icon,
          keywordsKey: item.keywordsKey,
          go: () =>
            navigate({
              to: item.to,
              params: { tenantSlug: access.tenant.slug },
              search: item.search as never,
            }),
        })),
      ]
    : [];

  const pages = platform
    ? [
        ...navLeaves(PLATFORM_NAV).map((item) => ({
          key: item.key,
          icon: item.icon,
          keywordsKey: undefined as string | undefined,
          go: () => navigate({ to: item.to }),
        })),
        ...PLATFORM_COMMAND_ALIASES.map((item) => ({
          key: item.key,
          icon: item.icon,
          keywordsKey: item.keywordsKey,
          go: () => navigate({ to: item.to, search: item.search as never }),
        })),
      ]
    : tenantPages;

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
                  value={`page ${t(`nav:items.${p.key}` as never)}${p.keywordsKey ? ` ${t(`nav:commandKeywords.${p.keywordsKey}` as never)}` : ""}`}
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
            <CommandItem
              value={`theme light ${t("shell:theme.light")}`}
              onSelect={() => run(() => setMode("light"))}
            >
              <SunIcon />
              {t("shell:theme.light")}
            </CommandItem>
            <CommandItem
              value={`theme dark ${t("shell:theme.dark")}`}
              onSelect={() => run(() => setMode("dark"))}
            >
              <MoonIcon />
              {t("shell:theme.dark")}
            </CommandItem>
            <CommandItem
              value={`theme system ${t("shell:theme.system")}`}
              onSelect={() => run(() => setMode("system"))}
            >
              <MonitorIcon />
              {t("shell:theme.system")}
            </CommandItem>
            {LOCALES.filter((l) => l !== i18n.language).map((l) => {
              const label = t("shell:language.switchTo", { language: t(`common:locales.${l}`) });
              return (
                <CommandItem
                  key={l}
                  value={`language ${l} ${t(`common:locales.${l}`)} ${label}`}
                  onSelect={() => run(() => chooseLocale(l))}
                >
                  <LanguagesIcon />
                  {label}
                </CommandItem>
              );
            })}
          </CommandGroup>
          <CommandGroup heading={t("shell:command.account")}>
            <CommandItem
              value={`account api tokens personal token ${t("shell:userMenu.apiTokens")}`}
              onSelect={() => run(() => navigate({ to: "/account/api-tokens" }))}
            >
              <KeyIcon />
              {t("shell:userMenu.apiTokens")}
            </CommandItem>
            <CommandItem
              value={`account model keys api key ${t("shell:userMenu.modelKeys")}`}
              onSelect={() => run(() => navigate({ to: "/account/model-keys" }))}
            >
              <BotIcon />
              {t("shell:userMenu.modelKeys")}
            </CommandItem>
            <CommandItem
              value={`account llm model usage tokens cost ${t("shell:userMenu.myLlmUsage")}`}
              onSelect={() => run(() => navigate({ to: "/account/llm-usage" }))}
            >
              <BarChart3Icon />
              {t("shell:userMenu.myLlmUsage")}
            </CommandItem>
            <CommandItem
              value={`account password ${t("shell:userMenu.changePassword")}`}
              onSelect={() => run(() => navigate({ to: "/account/password" }))}
            >
              <KeyRoundIcon />
              {t("shell:userMenu.changePassword")}
            </CommandItem>
            <CommandItem
              value={`account sign out ${t("common:actions.signOut")}`}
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
