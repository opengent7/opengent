import type { PluginKey } from "~/features/model-gateway/api";

export type ExternalPluginKey = Exclude<PluginKey, "opengent">;

export type ConnectorCompat = {
  version: string;
  selfTier: boolean;
  dedicatedTier: boolean;
};

export const CONNECTOR_COMPAT: Record<ExternalPluginKey, ConnectorCompat> = {
  cliproxyapi: { version: "v8.1.40", selfTier: false, dedicatedTier: true },
  litellm: { version: "v1.83.14", selfTier: false, dedicatedTier: false },
  "new-api": { version: "v1.0.0-rc.53", selfTier: true, dedicatedTier: true },
  sub2api: { version: "0.2.33", selfTier: false, dedicatedTier: true },
};

export function connectorCompat(key: PluginKey): ConnectorCompat | null {
  return key === "opengent" ? null : CONNECTOR_COMPAT[key];
}
