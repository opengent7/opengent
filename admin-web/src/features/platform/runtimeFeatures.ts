import type { components } from "@opengent/sdk";

export type RuntimeFeature = components["schemas"]["RuntimeFeature"];

const FEATURE_KEYS = {
  trusted_issuer: "trusted_issuer",
  mcp_assertion: "mcp_assertion",
  "acp:qwen-code": "acp_qwen_code",
  "ide:code-server": "ide_code_server",
  "agent-packages": "agent_packages",
  managed_policy: "managed_policy",
  run_verify: "run_verify",
  hermetic_egress: "hermetic_egress",
  pre_pr_gate: "pre_pr_gate",
  provider_hot_reload: "provider_hot_reload",
} as const satisfies Record<RuntimeFeature, string>;

export type RuntimeFeatureKey = (typeof FEATURE_KEYS)[RuntimeFeature];

export const RUNTIME_FEATURES = Object.keys(FEATURE_KEYS) as RuntimeFeature[];

export function runtimeFeatureKey(feature: RuntimeFeature): RuntimeFeatureKey | undefined {
  return FEATURE_KEYS[feature as keyof typeof FEATURE_KEYS];
}

export function missingTrustedIssuer(features: readonly RuntimeFeature[]): boolean {
  return features.includes("mcp_assertion") && !features.includes("trusted_issuer");
}
