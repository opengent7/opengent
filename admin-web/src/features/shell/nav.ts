import {
  ChartNoAxesCombinedIcon,
  BlocksIcon,
  BotIcon,
  BotMessageSquareIcon,
  Building2Icon,
  CableIcon,
  ContainerIcon,
  CpuIcon,
  FolderKanbanIcon,
  GaugeIcon,
  HammerIcon,
  KeyIcon,
  KeyRoundIcon,
  LayersIcon,
  type LucideIcon,
  NetworkIcon,
  PackageIcon,
  PlugIcon,
  RouteIcon,
  ScrollTextIcon,
  ServerCogIcon,
  ServerIcon,
  SettingsIcon,
  ShieldCheckIcon,
  ShieldHalfIcon,
  SlidersHorizontalIcon,
  TimerResetIcon,
  UserPlusIcon,
  UsersIcon,
  WalletCardsIcon,
} from "lucide-react";

import type { Action } from "~/features/access/permissions";

/**
 * 侧边栏与命令面板共用的导航定义（需求文档 §10.1）。`path` 是相对租户（/t/$tenantSlug）或平台区（/platform）的路径；
 * 文案键在 nav 命名空间中。
 */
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
  | "/t/$tenantSlug/config/instance-classes"
  | "/t/$tenantSlug/config/custom-images"
  | "/t/$tenantSlug/config/lifecycle"
  | "/t/$tenantSlug/config/quotas"
  | "/t/$tenantSlug/config/model-providers"
  | "/t/$tenantSlug/config/model-gateway"
  | "/t/$tenantSlug/config/route-groups"
  | "/t/$tenantSlug/config/model-gateway-policies"
  | "/t/$tenantSlug/config/model-gateway-plugins"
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
  | "/platform/model-gateway-plugins"
  | "/platform/audit"
  | "/platform/settings";

export type NavItem<To extends string = TenantRoute | PlatformRoute> = {
  key: string;
  to: To;
  icon: LucideIcon;
  action?: Action;
  /**
   * 合并入口的子页面：侧边栏只显示一项，链接到第一个有权限的子页面，子页面顶部显示同组页签；命令面板仍逐个列出子页面。
   * 有 children 时 to 与 action 只是占位，可见性与链接由子页面决定。
   */
  children?: NavItem<To>[];
};
export type NavGroup<To extends string = TenantRoute | PlatformRoute> = {
  key: string;
  /** 不显示分组标题：首组只放概览，标题与侧边栏顶部的区域名重复。 */
  hideLabel?: boolean;
  items: NavItem<To>[];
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
            key: "modelGatewayPlugins",
            to: "/t/$tenantSlug/config/model-gateway-plugins",
            icon: PlugIcon,
            action: "model_gateway.manage",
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
            icon: KeyRoundIcon,
            action: "config.view",
          },
        ],
      },
    ],
  },
  {
    key: "organization",
    items: [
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
      {
        key: "egress",
        to: "/t/$tenantSlug/config/egress",
        icon: NetworkIcon,
        action: "config.view",
      },
    ],
  },
  {
    key: "records",
    items: [
      {
        key: "usage",
        to: "/t/$tenantSlug/usage",
        icon: ChartNoAxesCombinedIcon,
        action: "usage.view",
      },
      { key: "audit", to: "/t/$tenantSlug/audit", icon: ScrollTextIcon, action: "audit.view" },
    ],
  },
  {
    key: "tenantSystem",
    items: [
      {
        key: "quotas",
        to: "/t/$tenantSlug/config/quotas",
        icon: WalletCardsIcon,
        action: "config.view",
      },
      {
        key: "settings",
        to: "/t/$tenantSlug/settings",
        icon: SettingsIcon,
        action: "settings.view",
      },
    ],
  },
];

/** 所有可以直接打开的页面（合并入口展开为子页面），供命令面板与切换租户时匹配页面类型。 */
export function navLeaves<To extends string>(groups: NavGroup<To>[]): NavItem<To>[] {
  return groups.flatMap((g) => g.items.flatMap((i) => i.children ?? [i]));
}

/**
 * 按权限过滤导航：普通项看 action；合并入口只保留有权限的子页面，一个都没有时隐藏，链接改为第一个可见的子页面。
 */
export function visibleNav<To extends string>(
  groups: NavGroup<To>[],
  allowed: (action: Action | undefined) => boolean,
): NavGroup<To>[] {
  return groups
    .map((g) => ({
      ...g,
      items: g.items.flatMap((item): NavItem<To>[] => {
        if (!item.children) return allowed(item.action) ? [item] : [];
        const children = item.children.filter((c) => allowed(c.action));
        return children.length > 0 ? [{ ...item, to: children[0]!.to, children }] : [];
      }),
    }))
    .filter((g) => g.items.length > 0);
}

/** 合并入口在其任一子页面（含详情页）时高亮；普通项同 isNavActive。 */
export function isNavItemActive(
  item: NavItem,
  params: { tenantSlug?: string },
  pathname: string,
): boolean {
  return item.children
    ? item.children.some((c) => isNavActive(c.to, params, pathname))
    : isNavActive(item.to, params, pathname);
}

/**
 * 当前列表页所属合并入口的同组页签（已按权限过滤，至少两个才显示）。只在子页面本身显示，详情页不显示。
 */
export function sectionTabs<To extends string>(
  groups: NavGroup<To>[],
  params: { tenantSlug?: string },
  pathname: string,
): NavItem<To>[] {
  const normalized = pathname.length > 1 ? pathname.replace(/\/$/, "") : pathname;
  for (const item of groups.flatMap((g) => g.items)) {
    const children = item.children ?? [];
    const here = children.some(
      (c) => c.to.replace("$tenantSlug", params.tenantSlug ?? "") === normalized,
    );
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
      { key: "tenants", to: "/platform/tenants", icon: Building2Icon },
      { key: "allProjects", to: "/platform/projects", icon: FolderKanbanIcon },
      { key: "allUsers", to: "/platform/users", icon: UsersIcon },
      { key: "signupRequests", to: "/platform/signup-requests", icon: UserPlusIcon },
    ],
  },
  {
    key: "capacity",
    items: [
      { key: "plans", to: "/platform/plans", icon: WalletCardsIcon },
      { key: "pool", to: "/platform/pool", icon: ServerCogIcon },
    ],
  },
  {
    key: "runtime",
    items: [
      { key: "agentCatalog", to: "/platform/agents", icon: BotIcon },
      { key: "runtimes", to: "/platform/runtimes", icon: PackageIcon },
      { key: "imageBuild", to: "/platform/image-build", icon: HammerIcon },
      {
        key: "platformModelGatewayPlugins",
        to: "/platform/model-gateway-plugins",
        icon: PlugIcon,
      },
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

/** 当前路径对应的租户区页面（/t/acme/projects/prj_1 → /t/$tenantSlug/projects），用于切换租户时保留页面类型。 */
export function tenantSection(pathname: string): TenantRoute {
  const m = /^\/t\/[^/]+(\/.*)?$/.exec(pathname);
  const rest = m?.[1] ?? "";
  const item = navLeaves(TENANT_NAV)
    .filter((i) => i.to !== "/t/$tenantSlug")
    .find((i) => {
      const path = i.to.slice("/t/$tenantSlug".length);
      return rest === path || rest.startsWith(`${path}/`);
    });
  return item?.to ?? "/t/$tenantSlug";
}

/** 导航项是否是当前页面：概览与平台概览精确匹配，其余按前缀匹配。 */
export function isNavActive(
  to: string,
  params: { tenantSlug?: string },
  pathname: string,
): boolean {
  const path = to.replace("$tenantSlug", params.tenantSlug ?? "");
  if (to === "/t/$tenantSlug" || to === "/platform")
    return pathname === path || pathname === `${path}/`;
  return pathname === path || pathname.startsWith(`${path}/`);
}
