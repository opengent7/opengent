import type { components } from "@opengent/sdk";

import { compareSemver, DESKTOP_SEMVER_RE } from "~/features/desktop-releases/schema";

type Runtime = components["schemas"]["RuntimeVersion"];
type DesktopChannelPolicy = components["schemas"]["DesktopChannelPolicy"];

export type DesktopPolicyMismatch = {
  runtimeVersion: string;
  requiredClient: string;
  channel: DesktopChannelPolicy["channel"];
  reason: "minimumBelow" | "recommendedBelow" | "minimumUnset";
  actual?: string;
};

function normalizeSemver(raw: string): string | null {
  const trimmed = raw.trim().replace(/^v/i, "");
  return DESKTOP_SEMVER_RE.test(trimmed) ? trimmed : null;
}

export function findDesktopPolicyMismatches(
  runtimes: readonly Runtime[] | undefined,
  policies: readonly DesktopChannelPolicy[] | undefined,
): DesktopPolicyMismatch[] {
  if (!runtimes || !policies || runtimes.length === 0 || policies.length === 0) return [];
  const activeRuntimes = runtimes.filter((rt) => rt.is_default || rt.status === "published");
  const mismatches: DesktopPolicyMismatch[] = [];
  for (const rt of activeRuntimes) {
    const req = normalizeSemver(rt.min_client_version ?? "");
    if (!req) continue;
    for (const policy of policies) {
      const minVer = normalizeSemver(policy.minimum_version ?? "");
      const recVer = normalizeSemver(policy.recommended_version ?? "");
      if (minVer && compareSemver(minVer, req) < 0) {
        mismatches.push({
          runtimeVersion: rt.version,
          requiredClient: req,
          channel: policy.channel,
          reason: "minimumBelow",
          actual: minVer,
        });
      } else if (recVer && compareSemver(recVer, req) < 0) {
        mismatches.push({
          runtimeVersion: rt.version,
          requiredClient: req,
          channel: policy.channel,
          reason: "recommendedBelow",
          actual: recVer,
        });
      } else if (!minVer && policy.channel === "stable") {
        mismatches.push({
          runtimeVersion: rt.version,
          requiredClient: req,
          channel: policy.channel,
          reason: "minimumUnset",
        });
      }
    }
  }
  return mismatches;
}
