// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

export const IMAGE_BUILD_TABS = ["settings", "queue"] as const;
export type ImageBuildTab = (typeof IMAGE_BUILD_TABS)[number];

export const SYSTEM_SETTINGS_TABS = ["general", "security", "sandbox", "desktop"] as const;
export type SystemSettingsTab = (typeof SYSTEM_SETTINGS_TABS)[number];
