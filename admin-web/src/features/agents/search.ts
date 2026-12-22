export const AGENT_TABS = ["policy", "t3-policy", "requests"] as const;
export type AgentTab = (typeof AGENT_TABS)[number];
