// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

// 旧的 ?tab=versions 已并入 Provider 行的「版本」抽屉，路由 .catch("policy") 负责兼容旧链接。
export const AGENT_TABS = ["policy", "requests"] as const;
export type AgentTab = (typeof AGENT_TABS)[number];
