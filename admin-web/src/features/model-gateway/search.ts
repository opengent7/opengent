// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

export const PROVIDER_TABS = [
  "accounts",
  "models",
  "externalAccounts",
  "externalUsage",
  "reconciliation",
] as const;
export type ProviderTab = (typeof PROVIDER_TABS)[number];

export const ROUTE_GROUP_TABS = ["members", "health", "projects", "revisions"] as const;
export type RouteGroupTab = (typeof ROUTE_GROUP_TABS)[number];

export const ROUTE_GROUPS_VIEWS = ["groups", "health"] as const;
export type RouteGroupsView = (typeof ROUTE_GROUPS_VIEWS)[number];

export const POLICIES_TABS = ["rules", "pii"] as const;
export type PoliciesTab = (typeof POLICIES_TABS)[number];
