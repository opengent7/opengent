import type { PluginKey } from "~/features/model-gateway/api";

export type ExternalPluginKey = Exclude<PluginKey, "opengent">;

export type ConnectorCompat = {
  version: string;
  selfTier: boolean;
  dedicatedTier: boolean;
};

/** 静态兜底表：version 仅在插件目录拉取失败时显示；selfTier/dedicatedTier 为权威配置，升级 connector 时需同步维护。 */
export const CONNECTOR_COMPAT: Record<ExternalPluginKey, ConnectorCompat> = {
  cliproxyapi: { version: "v8.0.36", selfTier: false, dedicatedTier: true },
  litellm: { version: "v1.72.2", selfTier: false, dedicatedTier: false },
  "new-api": { version: "v1.0.0-rc.44", selfTier: true, dedicatedTier: true },
  sub2api: { version: "0.2.16", selfTier: false, dedicatedTier: true },
};

export function connectorCompat(key: PluginKey): ConnectorCompat | null {
  return key === "opengent" ? null : CONNECTOR_COMPAT[key];
}
