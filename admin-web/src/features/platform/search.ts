// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

export const IMAGE_BUILD_TABS = ["settings", "queue"] as const;
export type ImageBuildTab = (typeof IMAGE_BUILD_TABS)[number];

export const SYSTEM_SETTINGS_TABS = [
  "general",
  "security",
  "gateway",
  "sandbox",
  "desktop",
] as const;
export type SystemSettingsTab = (typeof SYSTEM_SETTINGS_TABS)[number];

export const RUNTIME_TABS = ["versions", "rollouts", "cli-overrides", "policy"] as const;
export type RuntimeTab = (typeof RUNTIME_TABS)[number];
