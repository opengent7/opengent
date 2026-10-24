import type { PluginKey } from "~/features/model-gateway/api";

export type ExternalPluginKey = Exclude<PluginKey, "opengent">;

/** 外部 connector 的兼容信息：锁定的后端版本。三者都已放行成员流量（产品负责人 2026-10-22）。 */
export type ConnectorCompat = {
  /** 已验证的外部后端版本（connector 锁定版本，docs/runtime/arch-model-gateway.md）。 */
  version: string;
  /**
   * 是否提供 self 管理级别（plan §6.1.1：后端只授予一个用户的凭据，目前只有 New API 普通用户的 PAT）。连接对话框只对这些插件
   * 提供 `management_scope: self`。
   */
  selfTier: boolean;
  /**
   * 是否提供 dedicated 管理级别（后端的全局管理凭据，只用于专属后端，plan §6.1.1 PR E.5）：三个 connector 都提供；是否可选还取决于
   * 平台是否为该插件打开"允许专属管理"（租户插件视图的 allow_dedicated_management）。
   */
  dedicatedTier: boolean;
};

/**
 * 静态兼容表，与服务端 connector 的锁定版本一致（docs/runtime/arch-model-gateway.md"外部 connector 与发布状态"）。
 * 已知情况（后端在上游出错时把上游错误文本写入自己的日志）的文案在 i18n `compat.known.<key>`。
 * 服务端尚无 connector 目录接口（plan §8），升级 connector 时同步修改这里。
 */
export const CONNECTOR_COMPAT: Record<ExternalPluginKey, ConnectorCompat> = {
  cliproxyapi: { version: "v8.0.36", selfTier: false, dedicatedTier: true },
  "new-api": { version: "v1.0.0-rc.44", selfTier: true, dedicatedTier: true },
  sub2api: { version: "0.2.16", selfTier: false, dedicatedTier: true },
};

export function connectorCompat(key: PluginKey): ConnectorCompat | null {
  return key === "opengent" ? null : CONNECTOR_COMPAT[key];
}
