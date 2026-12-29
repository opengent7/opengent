export const TARGET_TABS = ["nodes", "reclaimable", "access", "settings"] as const;
export type TargetTab = (typeof TARGET_TABS)[number];

export const POOL_TARGET_TABS = ["nodes", "reclaimable", "grants", "settings"] as const;
export type PoolTargetTab = (typeof POOL_TARGET_TABS)[number];

export type AnyTargetTab = TargetTab | PoolTargetTab;
