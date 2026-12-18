export const AGENT_TABS = ["policy", "requests"] as const;
export type AgentTab = (typeof AGENT_TABS)[number];
