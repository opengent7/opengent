// 标签页取值（URL search params）。放在不含组件的模块里：路由的 validateSearch 属于入口包，从页面组件模块导入这些常量
// 会把整个页面连同它的依赖一起打进入口。

export const SETTINGS_TABS = ["general", "branding", "sso", "security", "images", "plan"] as const;
export type SettingsTab = (typeof SETTINGS_TABS)[number];
