// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

export const AGENT_TABS = ["policy", "requests", "versions"] as const;
export type AgentTab = (typeof AGENT_TABS)[number];
