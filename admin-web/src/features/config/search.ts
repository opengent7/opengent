// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

/** URL 中可出现的 tab（含旧值以兼容旧链接）：presets 落到规则页，requests 落到规则页并打开申请抽屉。 */
export const EGRESS_TABS = ["rules", "presets", "requests", "blocks"] as const;
export type EgressTab = (typeof EGRESS_TABS)[number];

/** 页面实际展示的两个主 Tab。 */
export const EGRESS_MAIN_TABS = ["rules", "blocks"] as const satisfies readonly EgressTab[];
export type EgressMainTab = (typeof EGRESS_MAIN_TABS)[number];
