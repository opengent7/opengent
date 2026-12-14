// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

export const TARGET_TABS = ["nodes", "access", "settings"] as const;
export type TargetTab = (typeof TARGET_TABS)[number];

export const POOL_TARGET_TABS = ["nodes", "grants", "settings"] as const;
export type PoolTargetTab = (typeof POOL_TARGET_TABS)[number];

export type AnyTargetTab = TargetTab | PoolTargetTab;
