import type { components } from "@opengent/sdk";

export type RuntimeFeature = components["schemas"]["RuntimeFeature"];

const FEATURE_KEYS = {
  trusted_issuer: "trusted_issuer",
  mcp_assertion: "mcp_assertion",
  "acp:qwen-code": "acp_qwen_code",
  "ide:code-server": "ide_code_server",
  "agent-packages": "agent_packages",
  managed_policy: "managed_policy",
} as const satisfies Record<RuntimeFeature, string>;

type RuntimeFeatureKey = (typeof FEATURE_KEYS)[RuntimeFeature];

export const RUNTIME_FEATURES = Object.keys(FEATURE_KEYS) as RuntimeFeature[];

export function runtimeFeatureKey(feature: RuntimeFeature): RuntimeFeatureKey {
  return FEATURE_KEYS[feature];
}

export function missingTrustedIssuer(features: readonly RuntimeFeature[]): boolean {
  return features.includes("mcp_assertion") && !features.includes("trusted_issuer");
}
