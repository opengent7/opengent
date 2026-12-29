import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useLocation, useNavigate } from "@tanstack/react-router";
import {
  BarChart3Icon,
  BotIcon,
  Building2Icon,
  ChevronLeftIcon,
  Clock3Icon,
  CopyIcon,
  KeyIcon,
  KeyRoundIcon,
  LanguagesIcon,
  LogOutIcon,
  MonitorIcon,
  MonitorSmartphoneIcon,
  MoonIcon,
  PlusIcon,
  ShieldIcon,
  SunIcon,
  TemplateIcon,
} from "~/components/icons";
import { type ComponentType, useEffect, useState } from "react";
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
import { toast } from "~/components/ui/toast";
import { can, membershipHasAdminAccess } from "~/features/access/permissions";
import { signOutAndRedirect } from "~/features/auth/session";
import { useCanCreateImage } from "~/features/custom-images/useImageAccess";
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

const GROUP_PREFIX = /^(create|action|page|tenant|theme|timezone|language|account)\s+/;
const MAX_COMMAND_ITEMS_PER_GROUP = 60;

type CommandEntry = {
  id: string;
  value: string;
  label: string;
  keywords?: string[];
  icon: ComponentType;
  onSelect: () => void;
};

export function filterCommand(value: string, search: string, keywords?: string[]): number {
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

function rankCommandEntries(
  entries: readonly CommandEntry[],
  search: string,
  limit = MAX_COMMAND_ITEMS_PER_GROUP,
): { visible: CommandEntry[]; total: number } {
  const query = search.trim();
  if (!query) {
    return {
      visible: entries.length > limit ? entries.slice(0, limit) : [...entries],
      total: entries.length,
    };
  }
  const scored: { entry: CommandEntry; score: number; index: number }[] = [];
  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i]!;
    const score = filterCommand(entry.value, query, entry.keywords);
    if (score > 0) scored.push({ entry, score, index: i });
  }
  scored.sort((a, b) => (b.score !== a.score ? b.score - a.score : a.index - b.index));
  const total = scored.length;
  const visible = scored.slice(0, limit).map((s) => s.entry);
  return { visible, total };
}

export function CommandMenu({ listenShortcut = true }: { listenShortcut?: boolean } = {}) {
  const open = useShellStore((s) => s.commandOpen);
  const setOpen = useShellStore((s) => s.setCommandOpen);

  useEffect(() => {
    if (!listenShortcut) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() === "k" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        setOpen(!useShellStore.getState().commandOpen);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [listenShortcut, setOpen]);

  if (!open) return null;
  return <CommandMenuDialog onOpenChange={setOpen} />;
}

function CommandMenuDialog({ onOpenChange }: { onOpenChange: (open: boolean) => void }) {
  const { t, i18n } = useTranslation(["shell", "nav", "common"]);
  const [search, setSearch] = useState("");
  const [activeValue, setActiveValue] = useState("");
  const setTimeZoneOpen = useShellStore((s) => s.setTimeZoneOpen);
  const lastConsolePath = useShellStore((s) => s.lastConsolePath);
  const me = useMe();
  const access = useCurrentAccess();
  const currentTenant = useCurrentTenant();
  const platform = useIsPlatformArea();
  const pathname = useLocation({ select: (location) => location.pathname });
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const setMode = useThemeStore((s) => s.setMode);
  const tenantDetail = useQuery({
    ...tenantQuery(access?.tenant.slug ?? ""),
    enabled: Boolean(access),
    initialData: currentTenant ?? undefined,
  });
  const gatewayEnabled = tenantDetail.data?.security_policy.instance_model_gateway ?? true;
  const canCreateTemplate = useCanCreateImage();

  const run = (fn: () => unknown) => {
    onOpenChange(false);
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
  const showBackToConsole = !platform && !access && Boolean(lastConsolePath);
  const backLocation = parseStoredLocation(lastConsolePath, "/");

  const pageEntries: CommandEntry[] = [
    ...(showBackToConsole
      ? [
          {
            id: "__back_to_console__",
            value: `page ${t("shell:sidebar.backToConsole")}`,
            label: t("shell:sidebar.backToConsole"),
            keywords: ["back", "console", "返回", "控制台"],
            icon: ChevronLeftIcon,
            onSelect: () =>
              run(() =>
                navigate({
                  to: backLocation.to as never,
                  search: backLocation.search as never,
                }),
              ),
          },
        ]
      : []),
    ...pages.map((p) => {
      const label = t(`nav:items.${p.key}` as never);
      const kwKey = `nav:commandKeywords.${p.keywordsKey}`;
      const keywords = i18n.exists(kwKey)
        ? String(t(kwKey as never))
            .split(/\s+/)
            .filter(Boolean)
        : undefined;
      return {
        id: p.key,
        value: `page ${label}`,
        label,
        keywords,
        icon: p.icon,
        onSelect: () => run(p.go),
      };
    }),
  ];

  const tenantEntries: CommandEntry[] = [
    ...(me.user.is_super_admin
      ? [
          {
            id: "__platform__",
            value: `tenant ${t("shell:tenantSwitcher.platform")}`,
            label: t("shell:tenantSwitcher.platform"),
            keywords: ["platform", "平台管理"],
            icon: ShieldIcon,
            onSelect: () => run(() => navigate({ to: "/platform" })),
          },
        ]
      : []),
    ...switchableTenants.map((m) => ({
      id: m.id,
      value: `tenant ${m.name}`,
      label: m.name,
      keywords: [m.slug, "tenant", "租户"],
      icon: Building2Icon,
      onSelect: () =>
        run(() => navigate({ to: tenantSection(pathname), params: { tenantSlug: m.slug } })),
    })),
  ];

  const preferenceEntries: CommandEntry[] = [
    {
      id: "theme-light",
      value: `theme ${t("shell:theme.light")}`,
      label: t("shell:theme.light"),
      keywords: ["theme", "light", "浅色", "外观"],
      icon: SunIcon,
      onSelect: () => run(() => setMode("light")),
    },
    {
      id: "theme-dark",
      value: `theme ${t("shell:theme.dark")}`,
      label: t("shell:theme.dark"),
      keywords: ["theme", "dark", "深色", "外观"],
      icon: MoonIcon,
      onSelect: () => run(() => setMode("dark")),
    },
    {
      id: "theme-system",
      value: `theme ${t("shell:theme.system")}`,
      label: t("shell:theme.system"),
      keywords: ["theme", "system", "系统", "外观"],
      icon: MonitorIcon,
      onSelect: () => run(() => setMode("system")),
    },
    {
      id: "timezone",
      value: `timezone ${t("shell:userMenu.timeZone")}`,
      label: t("shell:userMenu.timeZone"),
      keywords: ["timezone", "time", "zone", "时区"],
      icon: Clock3Icon,
      onSelect: () => run(() => setTimeZoneOpen(true)),
    },
    ...LOCALES.filter((l) => l !== i18n.language).map((l) => {
      const label = t("shell:language.switchTo", { language: t(`common:locales.${l}`) });
      return {
        id: `lang-${l}`,
        value: `language ${label}`,
        label,
        keywords: ["language", "语言", l, t(`common:locales.${l}`)],
        icon: LanguagesIcon,
        onSelect: () => run(() => chooseLocale(l)),
      };
    }),
  ];

  const accountEntries: CommandEntry[] = [
    {
      id: "account-api-tokens",
      value: `account ${t("shell:userMenu.apiTokens")}`,
      label: t("shell:userMenu.apiTokens"),
      keywords: ["account", "api", "tokens", "personal", "token"],
      icon: KeyIcon,
      onSelect: () => run(() => navigate({ to: "/account/api-tokens" })),
    },
    {
      id: "account-model-keys",
      value: `account ${t("shell:userMenu.modelKeys")}`,
      label: t("shell:userMenu.modelKeys"),
      keywords: ["account", "model", "keys", "api", "key", "虚拟密钥"],
      icon: BotIcon,
      onSelect: () => run(() => navigate({ to: "/account/model-keys" })),
    },
    {
      id: "account-my-llm-usage",
      value: `account ${t("shell:userMenu.myLlmUsage")}`,
      label: t("shell:userMenu.myLlmUsage"),
      keywords: ["account", "llm", "model", "usage", "tokens", "cost", "模型用量"],
      icon: BarChart3Icon,
      onSelect: () => run(() => navigate({ to: "/account/llm-usage" })),
    },
    {
      id: "account-sessions",
      value: `account ${t("shell:userMenu.sessions")}`,
      label: t("shell:userMenu.sessions"),
      keywords: ["account", "sessions", "devices", "登录", "设备", "会话"],
      icon: MonitorSmartphoneIcon,
      onSelect: () => run(() => navigate({ to: "/account/sessions" })),
    },
    {
      id: "account-password",
      value: `account ${t("shell:userMenu.changePassword")}`,
      label: t("shell:userMenu.changePassword"),
      keywords: ["account", "password", "密码"],
      icon: KeyRoundIcon,
      onSelect: () => run(() => navigate({ to: "/account/password" })),
    },
    {
      id: "account-sign-out",
      value: `account ${t("common:actions.signOut")}`,
      label: t("common:actions.signOut"),
      keywords: ["account", "sign", "out", "logout", "退出"],
      icon: LogOutIcon,
      onSelect: () => run(() => signOutAndRedirect(queryClient, navigate)),
    },
  ];

  const createEntries: CommandEntry[] =
    !platform && access && access.tenant.status === "active"
      ? [
          ...(can(access, "instances.view")
            ? [
                {
                  id: "create-instance",
                  value: `create ${t("shell:command.createInstance")}`,
                  label: t("shell:command.createInstance"),
                  keywords: ["create", "new", "instance", "vm", "sandbox", "新建", "创建", "实例"],
                  icon: PlusIcon,
                  onSelect: () =>
                    run(() =>
                      navigate({
                        to: "/t/$tenantSlug/instances",
                        params: { tenantSlug: access.tenant.slug },
                        search: { create: true },
                      }),
                    ),
                },
              ]
            : []),
          ...(canCreateTemplate
            ? [
                {
                  id: "create-template",
                  value: `create ${t("shell:command.createTemplate")}`,
                  label: t("shell:command.createTemplate"),
                  keywords: [
                    "create",
                    "build",
                    "new",
                    "template",
                    "image",
                    "构建",
                    "新建",
                    "模板",
                    "镜像",
                  ],
                  icon: TemplateIcon,
                  onSelect: () =>
                    run(() =>
                      navigate({
                        to: "/t/$tenantSlug/config/custom-images/new",
                        params: { tenantSlug: access.tenant.slug },
                      }),
                    ),
                },
              ]
            : []),
        ]
      : [];

  const actionEntries: CommandEntry[] = [
    {
      id: "action-copy-link",
      value: `action ${t("shell:command.copyLink")}`,
      label: t("shell:command.copyLink"),
      keywords: ["copy", "link", "url", "share", "复制", "链接"],
      icon: CopyIcon,
      onSelect: () =>
        run(async () => {
          try {
            await navigator.clipboard.writeText(window.location.href);
            toast.add({ type: "success", title: t("shell:command.linkCopied") });
          } catch {
            toast.add({ type: "error", title: t("common:actions.copyFailed") });
          }
        }),
    },
  ];

  const matchedCreate = rankCommandEntries(createEntries, search);
  const matchedPages = rankCommandEntries(pageEntries, search);
  const matchedTenants = rankCommandEntries(tenantEntries, search);
  const matchedActions = rankCommandEntries(actionEntries, search);
  const matchedPreferences = rankCommandEntries(preferenceEntries, search);
  const matchedAccount = rankCommandEntries(accountEntries, search);
  const visibleValues = [
    ...matchedCreate.visible,
    ...matchedPages.visible,
    ...matchedTenants.visible,
    ...matchedActions.visible,
    ...matchedPreferences.visible,
    ...matchedAccount.visible,
  ].map((item) => item.value);
  const effectiveValue =
    activeValue && visibleValues.includes(activeValue) ? activeValue : (visibleValues[0] ?? "");

  return (
    <CommandDialog
      open
      onOpenChange={onOpenChange}
      title={t("shell:command.title")}
      description={t("shell:command.description")}
    >
      <Command
        label={t("shell:command.title")}
        shouldFilter={false}
        value={effectiveValue}
        onValueChange={setActiveValue}
      >
        <CommandInput
          value={search}
          onValueChange={setSearch}
          placeholder={t("shell:command.placeholder")}
        />
        <CommandList aria-label={t("shell:command.title")}>
          <CommandEmpty>{t("shell:command.empty")}</CommandEmpty>
          {matchedCreate.visible.length > 0 ? (
            <CommandGroup heading={t("shell:command.create")}>
              {matchedCreate.visible.map((item) => (
                <CommandItem key={item.id} value={item.value} onSelect={item.onSelect}>
                  <item.icon />
                  {item.label}
                </CommandItem>
              ))}
            </CommandGroup>
          ) : null}
          {matchedPages.visible.length > 0 ? (
            <CommandGroup heading={t("shell:command.pages")}>
              {matchedPages.visible.map((item) => (
                <CommandItem key={item.id} value={item.value} onSelect={item.onSelect}>
                  <item.icon />
                  {item.label}
                </CommandItem>
              ))}
              {matchedPages.total > matchedPages.visible.length ? (
                <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                  {t("common:search.refineCount", {
                    count: matchedPages.visible.length,
                    total: matchedPages.total,
                  })}
                </p>
              ) : null}
            </CommandGroup>
          ) : null}
          {matchedTenants.visible.length > 0 ? (
            <CommandGroup heading={t("shell:command.tenants")}>
              {matchedTenants.visible.map((item) => (
                <CommandItem key={item.id} value={item.value} onSelect={item.onSelect}>
                  <item.icon />
                  {item.label}
                </CommandItem>
              ))}
              {matchedTenants.total > matchedTenants.visible.length ? (
                <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                  {t("common:search.refineCount", {
                    count: matchedTenants.visible.length,
                    total: matchedTenants.total,
                  })}
                </p>
              ) : null}
            </CommandGroup>
          ) : null}
          {matchedActions.visible.length > 0 ? (
            <CommandGroup heading={t("shell:command.actions")}>
              {matchedActions.visible.map((item) => (
                <CommandItem key={item.id} value={item.value} onSelect={item.onSelect}>
                  <item.icon />
                  {item.label}
                </CommandItem>
              ))}
            </CommandGroup>
          ) : null}
          {matchedPreferences.visible.length > 0 ? (
            <CommandGroup heading={t("shell:command.preferences")}>
              {matchedPreferences.visible.map((item) => (
                <CommandItem key={item.id} value={item.value} onSelect={item.onSelect}>
                  <item.icon />
                  {item.label}
                </CommandItem>
              ))}
            </CommandGroup>
          ) : null}
          {matchedAccount.visible.length > 0 ? (
            <CommandGroup heading={t("shell:command.account")}>
              {matchedAccount.visible.map((item) => (
                <CommandItem key={item.id} value={item.value} onSelect={item.onSelect}>
                  <item.icon />
                  {item.label}
                </CommandItem>
              ))}
            </CommandGroup>
          ) : null}
        </CommandList>
      </Command>
    </CommandDialog>
  );
}
