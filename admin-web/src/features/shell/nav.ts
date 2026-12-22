import {
  ActivityIcon,
  BellRingIcon,
  BlocksIcon,
  BotIcon,
  BotMessageSquareIcon,
  Building2Icon,
  CableIcon,
  ChartNoAxesCombinedIcon,
  ContainerIcon,
  CpuIcon,
  FileTextIcon,
  FlaskConicalIcon,
  FolderKanbanIcon,
  GaugeIcon,
  HammerIcon,
  KeyIcon,
  KeyRoundIcon,
  LayersIcon,
  type AppIcon,
  MailPlusIcon,
  MonitorDownIcon,
  NetworkIcon,
  PackageIcon,
  PaletteIcon,
  PlugIcon,
  RocketIcon,
  RouteIcon,
  ScrollTextIcon,
  ServerCogIcon,
  ServerIcon,
  SettingsIcon,
  ShieldAlertIcon,
  ShieldCheckIcon,
  ShieldHalfIcon,
  SlidersHorizontalIcon,
  TerminalIcon,
  TimerResetIcon,
  UserPlusIcon,
  UsersIcon,
  WalletCardsIcon,
} from "~/components/icons";

import type { Action } from "~/features/access/permissions";

export type TenantRoute =
  | "/t/$tenantSlug"
  | "/t/$tenantSlug/projects"
  | "/t/$tenantSlug/users"
  | "/t/$tenantSlug/service-accounts"
  | "/t/$tenantSlug/targets"
  | "/t/$tenantSlug/nodes"
  | "/t/$tenantSlug/instances"
  | "/t/$tenantSlug/agents"
  | "/t/$tenantSlug/capabilities"
  | "/t/$tenantSlug/eval"
  | "/t/$tenantSlug/config/secrets"
  | "/t/$tenantSlug/config/instance-classes"
  | "/t/$tenantSlug/config/custom-images"
  | "/t/$tenantSlug/config/lifecycle"
  | "/t/$tenantSlug/config/quotas"
  | "/t/$tenantSlug/config/model-providers"
  | "/t/$tenantSlug/config/model-gateway"
  | "/t/$tenantSlug/config/route-groups"
  | "/t/$tenantSlug/config/model-gateway-policies"
  | "/t/$tenantSlug/config/model-virtual-keys"
  | "/t/$tenantSlug/config/egress"
  | "/t/$tenantSlug/audit"
  | "/t/$tenantSlug/usage"
  | "/t/$tenantSlug/settings";
export type PlatformRoute =
  | "/platform"
  | "/platform/tenants"
  | "/platform/projects"
  | "/platform/users"
  | "/platform/signup-requests"
  | "/platform/plans"
  | "/platform/pool"
  | "/platform/agents"
  | "/platform/runtimes"
  | "/platform/image-build"
  | "/platform/audit"
  | "/platform/settings";

export type NavItem<To extends string = TenantRoute | PlatformRoute> = {
  key: string;
  to: To;
  icon: AppIcon;
  action?: Action;
  legacyOnly?: boolean;
  children?: NavItem<To>[];
};
export type CommandAlias<To extends string = TenantRoute | PlatformRoute> = {
  key: string;
  to: To;
  search?: Record<string, string>;
  keywordsKey?: string;
  icon: AppIcon;
  action?: Action;
  gatewayOnly?: boolean;
};
export type NavGroup<To extends string = TenantRoute | PlatformRoute> = {
  key: string;
  hideLabel?: boolean;
  items: NavItem<To>[];
};
export type VisibleNavOptions = {
  gatewayEnabled?: boolean;
};

export const TENANT_NAV: NavGroup<TenantRoute>[] = [
  {
    key: "workspace",
    items: [
      { key: "dashboard", to: "/t/$tenantSlug", icon: GaugeIcon, action: "dashboard.view" },
      {
        key: "projects",
        to: "/t/$tenantSlug/projects",
        icon: FolderKanbanIcon,
        action: "projects.view",
      },
    ],
  },
  {
    key: "agentResources",
    items: [
      {
        key: "capabilities",
        to: "/t/$tenantSlug/capabilities",
        icon: BlocksIcon,
        action: "capabilities.view",
      },
      { key: "agents", to: "/t/$tenantSlug/agents", icon: BotIcon, action: "agents.view" },
      {
        key: "agentEval",
        to: "/t/$tenantSlug/eval",
        icon: FlaskConicalIcon,
        action: "eval.manage",
      },
      {
        key: "models",
        to: "/t/$tenantSlug/config/model-gateway",
        icon: CableIcon,
        children: [
          {
            key: "modelGateway",
            to: "/t/$tenantSlug/config/model-gateway",
            icon: CableIcon,
            action: "model_gateway.manage",
          },
          {
            key: "routeGroups",
            to: "/t/$tenantSlug/config/route-groups",
            icon: RouteIcon,
            action: "model_gateway.manage",
          },
          {
            key: "modelGatewayPolicies",
            to: "/t/$tenantSlug/config/model-gateway-policies",
            icon: ShieldCheckIcon,
            action: "model_gateway_policy.read",
          },
          {
            key: "modelVirtualKeys",
            to: "/t/$tenantSlug/config/model-virtual-keys",
            icon: KeyIcon,
            action: "model_gateway.manage",
          },
          {
            key: "modelProviders",
            to: "/t/$tenantSlug/config/model-providers",
            icon: PlugIcon,
            action: "config.view",
            legacyOnly: true,
          },
        ],
      },
      {
        key: "secrets",
        to: "/t/$tenantSlug/config/secrets",
        icon: KeyRoundIcon,
        action: "config.view",
      },
    ],
  },
  {
    key: "environment",
    items: [
      {
        key: "instances",
        to: "/t/$tenantSlug/instances",
        icon: LayersIcon,
        action: "instances.view",
      },
      {
        key: "machines",
        to: "/t/$tenantSlug/targets",
        icon: ServerIcon,
        children: [
          {
            key: "targets",
            to: "/t/$tenantSlug/targets",
            icon: ServerIcon,
            action: "machines.view",
          },
          { key: "nodes", to: "/t/$tenantSlug/nodes", icon: CpuIcon, action: "machines.view" },
        ],
      },
      {
        key: "instanceTemplates",
        to: "/t/$tenantSlug/config/custom-images",
        icon: ContainerIcon,
        children: [
          {
            key: "customImages",
            to: "/t/$tenantSlug/config/custom-images",
            icon: ContainerIcon,
            action: "custom_images.view",
          },
          {
            key: "instanceClasses",
            to: "/t/$tenantSlug/config/instance-classes",
            icon: SlidersHorizontalIcon,
            action: "config.view",
          },
          {
            key: "lifecycle",
            to: "/t/$tenantSlug/config/lifecycle",
            icon: TimerResetIcon,
            action: "config.view",
          },
        ],
      },
      {
        key: "egress",
        to: "/t/$tenantSlug/config/egress",
        icon: NetworkIcon,
        action: "config.view",
      },
    ],
  },
  {
    key: "governance",
    items: [
      {
        key: "access",
        to: "/t/$tenantSlug/users",
        icon: UsersIcon,
        children: [
          { key: "users", to: "/t/$tenantSlug/users", icon: UsersIcon, action: "users.view" },
          {
            key: "serviceAccounts",
            to: "/t/$tenantSlug/service-accounts",
            icon: BotMessageSquareIcon,
            action: "service_accounts.view",
          },
        ],
      },
      {
        key: "consumption",
        to: "/t/$tenantSlug/usage",
        icon: ChartNoAxesCombinedIcon,
        children: [
          {
            key: "usage",
            to: "/t/$tenantSlug/usage",
            icon: ChartNoAxesCombinedIcon,
            action: "usage.view",
          },
          {
            key: "quotas",
            to: "/t/$tenantSlug/config/quotas",
            icon: WalletCardsIcon,
            action: "config.view",
          },
        ],
      },
      { key: "audit", to: "/t/$tenantSlug/audit", icon: ScrollTextIcon, action: "audit.view" },
      {
        key: "settings",
        to: "/t/$tenantSlug/settings",
        icon: SettingsIcon,
        action: "settings.view",
      },
    ],
  },
];

export const TENANT_COMMAND_ALIASES: CommandAlias<TenantRoute>[] = [
  {
    key: "modelGatewayHealth",
    to: "/t/$tenantSlug/config/route-groups",
    search: { view: "health" },
    keywordsKey: "modelGatewayHealth",
    icon: ActivityIcon,
    action: "model_gateway.manage",
    gatewayOnly: true,
  },
  {
    key: "modelGatewayPii",
    to: "/t/$tenantSlug/config/model-gateway-policies",
    search: { tab: "pii" },
    keywordsKey: "modelGatewayPii",
    icon: ShieldCheckIcon,
    action: "model_gateway.manage",
    gatewayOnly: true,
  },
  {
    key: "modelGatewayPlugins",
    to: "/t/$tenantSlug/config/model-gateway",
    search: { drawer: "plugins" },
    keywordsKey: "modelGatewayPlugins",
    icon: BlocksIcon,
    action: "model_gateway.manage",
    gatewayOnly: true,
  },
  {
    key: "modelGatewayMagpiePlugins",
    to: "/t/$tenantSlug/config/model-gateway",
    search: { drawer: "magpie-plugins" },
    keywordsKey: "modelGatewayMagpiePlugins",
    icon: PlugIcon,
    action: "model_gateway.manage",
    gatewayOnly: true,
  },
  {
    key: "modelGatewaySettings",
    to: "/t/$tenantSlug/config/model-gateway",
    search: { drawer: "settings" },
    keywordsKey: "modelGatewaySettings",
    icon: SlidersHorizontalIcon,
    action: "model_gateway.manage",
    gatewayOnly: true,
  },
  {
    key: "agentT3Policy",
    to: "/t/$tenantSlug/agents",
    search: { tab: "t3-policy" },
    keywordsKey: "agentT3Policy",
    icon: ShieldCheckIcon,
    action: "agents.view",
  },
  {
    key: "agentProviderRequests",
    to: "/t/$tenantSlug/agents",
    search: { tab: "requests" },
    keywordsKey: "agentProviderRequests",
    icon: BotIcon,
    action: "agents.view",
  },
  {
    key: "egressRequests",
    to: "/t/$tenantSlug/config/egress",
    search: { tab: "requests", status: "pending" },
    keywordsKey: "egressRequests",
    icon: NetworkIcon,
    action: "config.view",
  },
  {
    key: "egressBlocks",
    to: "/t/$tenantSlug/config/egress",
    search: { tab: "blocks" },
    keywordsKey: "egressBlocks",
    icon: ShieldAlertIcon,
    action: "config.view",
  },
  {
    key: "capabilitiesMcp",
    to: "/t/$tenantSlug/capabilities",
    search: { tab: "mcp" },
    keywordsKey: "capabilitiesMcp",
    icon: ServerCogIcon,
    action: "capabilities.view",
  },
  {
    key: "capabilitiesPlugins",
    to: "/t/$tenantSlug/capabilities",
    search: { tab: "plugins" },
    keywordsKey: "capabilitiesPlugins",
    icon: PlugIcon,
    action: "capabilities.view",
  },
  {
    key: "capabilitiesInstructions",
    to: "/t/$tenantSlug/capabilities",
    search: { tab: "instructions" },
    keywordsKey: "capabilitiesInstructions",
    icon: FileTextIcon,
    action: "capabilities.view",
  },
  {
    key: "capabilitiesSubagents",
    to: "/t/$tenantSlug/capabilities",
    search: { tab: "subagents" },
    keywordsKey: "capabilitiesSubagents",
    icon: BotMessageSquareIcon,
    action: "capabilities.view",
  },
  {
    key: "customImagesPending",
    to: "/t/$tenantSlug/config/custom-images",
    search: { approval: "pending" },
    keywordsKey: "customImagesPending",
    icon: ContainerIcon,
    action: "custom_images.view",
  },
  {
    key: "customImagesPolicy",
    to: "/t/$tenantSlug/config/custom-images",
    search: { tab: "policy" },
    keywordsKey: "customImagesPolicy",
    icon: SlidersHorizontalIcon,
    action: "settings.view",
  },
  {
    key: "userInvitations",
    to: "/t/$tenantSlug/users",
    search: { tab: "invitations" },
    keywordsKey: "userInvitations",
    icon: MailPlusIcon,
    action: "users.view",
  },
  {
    key: "llmUsage",
    to: "/t/$tenantSlug/usage",
    search: { view: "llm" },
    keywordsKey: "llmUsage",
    icon: ChartNoAxesCombinedIcon,
    action: "usage.view",
  },
  {
    key: "settingsBranding",
    to: "/t/$tenantSlug/settings",
    search: { tab: "branding" },
    keywordsKey: "settingsBranding",
    icon: PaletteIcon,
    action: "settings.view",
  },
  {
    key: "settingsSso",
    to: "/t/$tenantSlug/settings",
    search: { tab: "sso" },
    keywordsKey: "settingsSso",
    icon: KeyRoundIcon,
    action: "settings.view",
  },
  {
    key: "settingsSecurity",
    to: "/t/$tenantSlug/settings",
    search: { tab: "security" },
    keywordsKey: "settingsSecurity",
    icon: ShieldCheckIcon,
    action: "settings.view",
  },
  {
    key: "settingsIntegrations",
    to: "/t/$tenantSlug/settings",
    search: { tab: "integrations" },
    keywordsKey: "settingsIntegrations",
    icon: BellRingIcon,
    action: "settings.view",
  },
];

export const PLATFORM_COMMAND_ALIASES: CommandAlias<PlatformRoute>[] = [
  {
    key: "platformModelGatewayPlugins",
    to: "/platform/settings",
    search: { tab: "gateway" },
    keywordsKey: "platformModelGatewayPlugins",
    icon: BlocksIcon,
  },
  {
    key: "platformSettingsSecurity",
    to: "/platform/settings",
    search: { tab: "security" },
    keywordsKey: "platformSettingsSecurity",
    icon: ShieldCheckIcon,
  },
  {
    key: "platformSettingsSandbox",
    to: "/platform/settings",
    search: { tab: "sandbox" },
    keywordsKey: "platformSettingsSandbox",
    icon: ServerCogIcon,
  },
  {
    key: "platformSettingsDesktop",
    to: "/platform/settings",
    search: { tab: "desktop" },
    keywordsKey: "platformSettingsDesktop",
    icon: MonitorDownIcon,
  },
  {
    key: "platformRuntimeRollouts",
    to: "/platform/runtimes",
    search: { tab: "rollouts" },
    keywordsKey: "platformRuntimeRollouts",
    icon: RocketIcon,
  },
  {
    key: "platformRuntimePolicy",
    to: "/platform/runtimes",
    search: { tab: "policy" },
    keywordsKey: "platformRuntimePolicy",
    icon: SlidersHorizontalIcon,
  },
  {
    key: "platformRuntimeCliOverrides",
    to: "/platform/runtimes",
    search: { tab: "cli-overrides" },
    keywordsKey: "platformRuntimeCliOverrides",
    icon: TerminalIcon,
  },
  {
    key: "platformImageBuildQueue",
    to: "/platform/image-build",
    search: { tab: "queue" },
    keywordsKey: "platformImageBuildQueue",
    icon: HammerIcon,
  },
];

export function visibleCommandAliases<To extends string>(
  aliases: CommandAlias<To>[],
  allowed: (action: Action | undefined) => boolean,
  options?: VisibleNavOptions,
): CommandAlias<To>[] {
  const gatewayOn = options?.gatewayEnabled ?? true;
  return aliases.filter((a) => allowed(a.action) && (!a.gatewayOnly || gatewayOn));
}

export function navLeaves<To extends string>(groups: NavGroup<To>[]): NavItem<To>[] {
  return groups.flatMap((g) => g.items.flatMap((i) => i.children ?? [i]));
}

function isChildVisible<To extends string>(
  item: NavItem<To>,
  allowed: (action: Action | undefined) => boolean,
  options?: VisibleNavOptions,
): boolean {
  if (!allowed(item.action)) return false;
  if (item.legacyOnly) {
    const gatewayOn = options?.gatewayEnabled ?? true;
    if (gatewayOn && allowed("model_gateway.manage")) return false;
  }
  return true;
}

export function visibleNav<To extends string>(
  groups: NavGroup<To>[],
  allowed: (action: Action | undefined) => boolean,
  options?: VisibleNavOptions,
): NavGroup<To>[] {
  return groups
    .map((g) => ({
      ...g,
      items: g.items.flatMap((item): NavItem<To>[] => {
        if (!item.children) return isChildVisible(item, allowed, options) ? [item] : [];
        const children = item.children.filter((c) => isChildVisible(c, allowed, options));
        return children.length > 0 ? [{ ...item, to: children[0]!.to, children }] : [];
      }),
    }))
    .filter((g) => g.items.length > 0);
}

export function isNavTabActive(
  item: NavItem,
  params: { tenantSlug?: string },
  pathname: string,
): boolean {
  return isNavActive(item.to, params, pathname);
}

export function isNavItemActive(
  item: NavItem,
  params: { tenantSlug?: string },
  pathname: string,
): boolean {
  return item.children
    ? item.children.some((c) => isNavTabActive(c, params, pathname))
    : isNavTabActive(item, params, pathname);
}

export function sectionTabs<To extends string>(
  groups: NavGroup<To>[],
  params: { tenantSlug?: string },
  pathname: string,
): NavItem<To>[] {
  const normalized = pathname.length > 1 ? pathname.replace(/\/$/, "") : pathname;
  for (const item of groups.flatMap((g) => g.items)) {
    const children = item.children ?? [];
    const here = children.some((c) => isNavActive(c.to, params, normalized));
    if (here && children.length > 1) return children;
  }
  return [];
}

export const PLATFORM_NAV: NavGroup<PlatformRoute>[] = [
  {
    key: "platform",
    hideLabel: true,
    items: [{ key: "overview", to: "/platform", icon: GaugeIcon }],
  },
  {
    key: "tenancy",
    items: [
      {
        key: "tenantManagement",
        to: "/platform/tenants",
        icon: Building2Icon,
        children: [
          { key: "tenants", to: "/platform/tenants", icon: Building2Icon },
          { key: "signupRequests", to: "/platform/signup-requests", icon: UserPlusIcon },
        ],
      },
      {
        key: "platformDirectory",
        to: "/platform/projects",
        icon: FolderKanbanIcon,
        children: [
          { key: "allProjects", to: "/platform/projects", icon: FolderKanbanIcon },
          { key: "allUsers", to: "/platform/users", icon: UsersIcon },
        ],
      },
    ],
  },
  {
    key: "runtime",
    items: [
      {
        key: "platformCapacity",
        to: "/platform/plans",
        icon: WalletCardsIcon,
        children: [
          { key: "plans", to: "/platform/plans", icon: WalletCardsIcon },
          { key: "pool", to: "/platform/pool", icon: ServerCogIcon },
        ],
      },
      { key: "agentCatalog", to: "/platform/agents", icon: BotIcon },
      { key: "runtimes", to: "/platform/runtimes", icon: PackageIcon },
      { key: "imageBuild", to: "/platform/image-build", icon: HammerIcon },
    ],
  },
  {
    key: "system",
    items: [
      { key: "platformAudit", to: "/platform/audit", icon: ShieldHalfIcon },
      { key: "systemSettings", to: "/platform/settings", icon: SettingsIcon },
    ],
  },
];

export function tenantSection(pathname: string): TenantRoute {
  const m = /^\/t\/[^/]+(\/.*)?$/.exec(pathname);
  const rest = m?.[1] ?? "";
  if (rest === "/operations" || rest.startsWith("/operations/")) {
    return "/t/$tenantSlug/instances";
  }
  const item = navLeaves(TENANT_NAV)
    .filter((i) => i.to !== "/t/$tenantSlug")
    .find((i) => {
      const path = i.to.slice("/t/$tenantSlug".length);
      return rest === path || rest.startsWith(`${path}/`);
    });
  return item?.to ?? "/t/$tenantSlug";
}

export function isNavActive(
  to: string,
  params: { tenantSlug?: string },
  pathname: string,
): boolean {
  const path = to.replace("$tenantSlug", params.tenantSlug ?? "");
  if (to === "/t/$tenantSlug" || to === "/platform")
    return pathname === path || pathname === `${path}/`;
  if (to === "/t/$tenantSlug/instances") {
    const opsPrefix = `/t/${params.tenantSlug ?? ""}/operations`;
    if (pathname === opsPrefix || pathname.startsWith(`${opsPrefix}/`)) return true;
  }
  return pathname === path || pathname.startsWith(`${path}/`);
}
