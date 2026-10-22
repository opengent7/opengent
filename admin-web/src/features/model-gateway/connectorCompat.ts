import type { PluginKey } from "~/features/model-gateway/api";

export type ExternalPluginKey = Exclude<PluginKey, "opengent">;

/** 外部 connector 的兼容信息：锁定的后端版本，以及是否已放行成员流量。 */
export type ConnectorCompat = {
  /** 已验证的外部后端版本（connector 锁定版本，docs/runtime/arch-model-gateway.md）。 */
  version: string;
  /** BLOCKED：可以路由，但在外部后端修复正文日志问题前只用于开发与隔离验证，不承载成员流量。 */
  blocked: boolean;
};

/**
 * 静态兼容表，与服务端 connector 的锁定版本和发布状态一致（docs/runtime/arch-model-gateway.md"外部 connector 与发布状态"）。
 * 服务端尚无 connector 目录接口（plan §8），升级 connector 时同步修改这里。
 */
export const CONNECTOR_COMPAT: Record<ExternalPluginKey, ConnectorCompat> = {
  cliproxyapi: { version: "v8.0.36", blocked: true },
  "new-api": { version: "v1.0.0-rc.44", blocked: true },
  sub2api: { version: "0.2.16", blocked: true },
};

export function connectorCompat(key: PluginKey): ConnectorCompat | null {
  return key === "opengent" ? null : CONNECTOR_COMPAT[key];
}
