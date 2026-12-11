import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useLocation, useNavigate } from "@tanstack/react-router";
import {
  ArrowLeftIcon,
  BarChart3Icon,
  BotIcon,
  Building2Icon,
  Clock3Icon,
  KeyIcon,
  KeyRoundIcon,
  LanguagesIcon,
  LogOutIcon,
  MonitorIcon,
  MonitorSmartphoneIcon,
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
  tenantSection,
  visibleCommandAliases,
  visibleNav,
} from "~/features/shell/nav";
import { parseStoredLocation, useShellStore } from "~/features/shell/store";
import { tenantQuery } from "~/features/tenants/api";
import { chooseLocale, LOCALES } from "~/i18n";
import { useThemeStore } from "~/stores/theme";

const GROUP_PREFIX = /^(page|tenant|theme|timezone|language|account)\s+/;

/**
 * 双语命令面板匹配器：按空白拆词做严格子串交集匹配，避免 cmdk 默认模糊打分把
 * `"sso"` 误匹配到含 `s...o` 的无关条目（如 `dashboard` / `workspace`）。
 */
function filterCommand(value: string, search: string, keywords?: string[]): number {
  const query = search.trim().toLowerCase();
  if (!query) return 1;
  const title = value.toLowerCase().replace(GROUP_PREFIX, "");
  const kwTokens = (keywords ?? []).flatMap((k) => k.toLowerCase().split(/\s+/)).filter(Boolean);
  const haystack = `${title} ${kwTokens.join(" ")}`;
  const terms = query.split(/\s+/).filter(Boolean);
  if (!terms.every((term) => haystack.includes(term))) return 0;
  if (title === query) return 1;
  if (title.startsWith(query)) return 0.95;
  if (title.includes(query)) return 0.9;
  if (kwTokens.some((kw) => kw === query)) return 0.85;
  if (terms.every((term) => kwTokens.some((kw) => kw === term || kw.startsWith(term)))) {
    return 0.75;
  }
  if (terms.every((term) => title.includes(term))) return 0.7;
  return 0.5;
}

export function CommandMenu() {
  const { t, i18n } = useTranslation(["shell", "nav", "common"]);
  const open = useShellStore((s) => s.commandOpen);
  const setOpen = useShellStore((s) => s.setCommandOpen);
  const setTimeZoneOpen = useShellStore((s) => s.setTimeZoneOpen);
  const lastConsolePath = useShellStore((s) => s.lastConsolePath);
  const me = useMe();
  const access = useCurrentAccess();
  const currentTenant = useCurrentTenant();
  const platform = useIsPlatformArea();
  const { pathname } = useLocation();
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
          keywordsKey: item.key,
          go: () => navigate({ to: item.to, params: { tenantSlug: access.tenant.slug } }),
        })),
        ...visibleCommandAliases(
          TENANT_COMMAND_ALIASES,
          (action) => !action || can(access, action),
          { gatewayEnabled },
        ).map((item) => ({
          key: item.key,
          icon: item.icon,
          keywordsKey: item.keywordsKey ?? item.key,
          go: () =>
            navigate({
              to: item.to,
              params: { tenantSlug: access.tenant.slug },
              search: item.search as never,
            }),
        })),
      ]
    : [];

  const platformPages = [
    ...navLeaves(PLATFORM_NAV).map((item) => ({
      key: item.key,
      icon: item.icon,
      keywordsKey: item.key,
      go: () => navigate({ to: item.to }),
    })),
    ...PLATFORM_COMMAND_ALIASES.map((item) => ({
      key: item.key,
      icon: item.icon,
      keywordsKey: item.keywordsKey ?? item.key,
      go: () => navigate({ to: item.to, search: item.search as never }),
    })),
  ];

  const showPlatformFallback =
    !platform &&
    !access &&
    me.user.is_super_admin &&
    Boolean(lastConsolePath?.startsWith("/platform"));
  const pages = platform || showPlatformFallback ? platformPages : tenantPages;

  const switchableTenants = me.tenants.filter(
    (m) => m.status === "active" && (me.user.is_super_admin || membershipHasAdminAccess(m)),
  );
  const showTenantsGroup = me.user.is_super_admin || switchableTenants.length > 0;

  const showBackToConsole = !platform && !access && Boolean(lastConsolePath);
  const backLocation = parseStoredLocation(lastConsolePath, "/");

  return (
    <CommandDialog
      open={open}
      onOpenChange={setOpen}
      title={t("shell:command.title")}
      description={t("shell:command.description")}
    >
      <Command label={t("shell:command.title")} filter={filterCommand}>
        <CommandInput placeholder={t("shell:command.placeholder")} />
        <CommandList aria-label={t("shell:command.title")}>
          <CommandEmpty>{t("shell:command.empty")}</CommandEmpty>
          {pages.length > 0 || showBackToConsole ? (
            <CommandGroup heading={t("shell:command.pages")}>
              {showBackToConsole ? (
                <CommandItem
                  value={`page ${t("shell:sidebar.backToConsole")}`}
                  keywords={["back", "console", "返回", "控制台"]}
                  onSelect={() =>
                    run(() =>
                      navigate({
                        to: backLocation.to as never,
                        search: backLocation.search as never,
                      }),
                    )
                  }
                >
                  <ArrowLeftIcon />
                  {t("shell:sidebar.backToConsole")}
                </CommandItem>
              ) : null}
              {pages.map((p) => {
                const kwKey = `nav:commandKeywords.${p.keywordsKey}`;
                const keywords = i18n.exists(kwKey)
                  ? String(t(kwKey as never))
                      .split(/\s+/)
                      .filter(Boolean)
                  : undefined;
                return (
                  <CommandItem
                    key={p.key}
                    value={`page ${t(`nav:items.${p.key}` as never)}`}
                    keywords={keywords}
                    onSelect={() => run(p.go)}
                  >
                    <p.icon />
                    {t(`nav:items.${p.key}` as never)}
                  </CommandItem>
                );
              })}
            </CommandGroup>
          ) : null}
          {showTenantsGroup ? (
            <CommandGroup heading={t("shell:command.tenants")}>
              {me.user.is_super_admin ? (
                <CommandItem
                  value={`tenant ${t("shell:tenantSwitcher.platform")}`}
                  keywords={["platform", "平台管理"]}
                  onSelect={() => run(() => navigate({ to: "/platform" }))}
                >
                  <ShieldIcon />
                  {t("shell:tenantSwitcher.platform")}
                </CommandItem>
              ) : null}
              {switchableTenants.map((m) => (
                <CommandItem
                  key={m.id}
                  value={`tenant ${m.name}`}
                  keywords={[m.slug, "tenant", "租户"]}
                  onSelect={() =>
                    run(() =>
                      navigate({ to: tenantSection(pathname), params: { tenantSlug: m.slug } }),
                    )
                  }
                >
                  <Building2Icon />
                  {m.name}
                </CommandItem>
              ))}
            </CommandGroup>
          ) : null}
          <CommandGroup heading={t("shell:command.preferences")}>
            <CommandItem
              value={`theme ${t("shell:theme.light")}`}
              keywords={["theme", "light", "浅色", "外观"]}
              onSelect={() => run(() => setMode("light"))}
            >
              <SunIcon />
              {t("shell:theme.light")}
            </CommandItem>
            <CommandItem
              value={`theme ${t("shell:theme.dark")}`}
              keywords={["theme", "dark", "深色", "外观"]}
              onSelect={() => run(() => setMode("dark"))}
            >
              <MoonIcon />
              {t("shell:theme.dark")}
            </CommandItem>
            <CommandItem
              value={`theme ${t("shell:theme.system")}`}
              keywords={["theme", "system", "系统", "外观"]}
              onSelect={() => run(() => setMode("system"))}
            >
              <MonitorIcon />
              {t("shell:theme.system")}
            </CommandItem>
            <CommandItem
              value={`timezone ${t("shell:userMenu.timeZone")}`}
              keywords={["timezone", "time", "zone", "时区"]}
              onSelect={() => run(() => setTimeZoneOpen(true))}
            >
              <Clock3Icon />
              {t("shell:userMenu.timeZone")}
            </CommandItem>
            {LOCALES.filter((l) => l !== i18n.language).map((l) => {
              const label = t("shell:language.switchTo", { language: t(`common:locales.${l}`) });
              return (
                <CommandItem
                  key={l}
                  value={`language ${label}`}
                  keywords={["language", "语言", l, t(`common:locales.${l}`)]}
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
              value={`account ${t("shell:userMenu.apiTokens")}`}
              keywords={["account", "api", "tokens", "personal", "token"]}
              onSelect={() => run(() => navigate({ to: "/account/api-tokens" }))}
            >
              <KeyIcon />
              {t("shell:userMenu.apiTokens")}
            </CommandItem>
            <CommandItem
              value={`account ${t("shell:userMenu.modelKeys")}`}
              keywords={["account", "model", "keys", "api", "key", "虚拟密钥"]}
              onSelect={() => run(() => navigate({ to: "/account/model-keys" }))}
            >
              <BotIcon />
              {t("shell:userMenu.modelKeys")}
            </CommandItem>
            <CommandItem
              value={`account ${t("shell:userMenu.myLlmUsage")}`}
              keywords={["account", "llm", "model", "usage", "tokens", "cost", "模型用量"]}
              onSelect={() => run(() => navigate({ to: "/account/llm-usage" }))}
            >
              <BarChart3Icon />
              {t("shell:userMenu.myLlmUsage")}
            </CommandItem>
            <CommandItem
              value={`account ${t("shell:userMenu.sessions")}`}
              keywords={["account", "sessions", "devices", "登录", "设备", "会话"]}
              onSelect={() => run(() => navigate({ to: "/account/sessions" }))}
            >
              <MonitorSmartphoneIcon />
              {t("shell:userMenu.sessions")}
            </CommandItem>
            <CommandItem
              value={`account ${t("shell:userMenu.changePassword")}`}
              keywords={["account", "password", "密码"]}
              onSelect={() => run(() => navigate({ to: "/account/password" }))}
            >
              <KeyRoundIcon />
              {t("shell:userMenu.changePassword")}
            </CommandItem>
            <CommandItem
              value={`account ${t("common:actions.signOut")}`}
              keywords={["account", "sign", "out", "logout", "退出"]}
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
