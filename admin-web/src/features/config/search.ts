// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

export const EGRESS_TABS = ["rules", "presets", "requests", "blocks"] as const;
export type EgressTab = (typeof EGRESS_TABS)[number];
