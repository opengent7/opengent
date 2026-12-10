// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

export const SETTINGS_TABS = ["general", "branding", "sso", "security", "integrations"] as const;
export type SettingsTab = (typeof SETTINGS_TABS)[number];
export const LEGACY_SETTINGS_TABS = [...SETTINGS_TABS, "images", "plan"] as const;
export type LegacySettingsTab = (typeof LEGACY_SETTINGS_TABS)[number];
