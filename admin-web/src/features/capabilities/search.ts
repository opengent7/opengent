// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

export const CAPABILITY_TABS = ["skills", "mcp", "plugins", "instructions", "subagents"] as const;
export type CapabilityTab = (typeof CAPABILITY_TABS)[number];
