export const EGRESS_TABS = ["rules", "presets", "requests", "blocks"] as const;
export type EgressTab = (typeof EGRESS_TABS)[number];

export const EGRESS_MAIN_TABS = ["rules", "blocks"] as const satisfies readonly EgressTab[];
export type EgressMainTab = (typeof EGRESS_MAIN_TABS)[number];
