export const EXTERNAL_PLUGIN_KEYS = ["cliproxyapi", "litellm", "new-api", "sub2api"] as const;
export type ExternalPluginKey = (typeof EXTERNAL_PLUGIN_KEYS)[number];
