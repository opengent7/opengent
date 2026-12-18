export const CAPABILITY_TABS = ["skills", "mcp", "plugins", "instructions", "subagents"] as const;
export type CapabilityTab = (typeof CAPABILITY_TABS)[number];
