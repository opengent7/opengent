import type { components } from "@opengent/sdk";

export type RuntimeFeature = components["schemas"]["RuntimeFeature"];

/**
 * 每个 Runtime 能力对应的 i18n key（`platform:runtimes.features.items.<key>`）。
 * 用 Record 约束 OpenAPI 新增枚举值时这里编译失败；`acp:qwen-code`、`ide:code-server` 含冒号，`agent-packages` 含连字符，统一映射为下划线 key。
 */
const FEATURE_KEYS = {
  trusted_issuer: "trusted_issuer",
  mcp_assertion: "mcp_assertion",
  "acp:qwen-code": "acp_qwen_code",
  "ide:code-server": "ide_code_server",
  "agent-packages": "agent_packages",
} as const satisfies Record<RuntimeFeature, string>;

type RuntimeFeatureKey = (typeof FEATURE_KEYS)[RuntimeFeature];

/** 表单展示顺序与 OpenAPI 枚举一致。 */
export const RUNTIME_FEATURES = Object.keys(FEATURE_KEYS) as RuntimeFeature[];

export function runtimeFeatureKey(feature: RuntimeFeature): RuntimeFeatureKey {
  return FEATURE_KEYS[feature];
}

/** mcp_assertion 依赖 trusted_issuer；只作提示，是否接受以服务端校验为准。 */
export function missingTrustedIssuer(features: readonly RuntimeFeature[]): boolean {
  return features.includes("mcp_assertion") && !features.includes("trusted_issuer");
}
