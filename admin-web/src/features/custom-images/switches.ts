import type { components } from "@opengent/sdk";

import type { TenantImagePolicy, TenantImagePolicyView } from "~/features/custom-images/api";

export type ImagePolicySwitchFloor = components["schemas"]["ImagePolicySwitchFloor"];
export type ImagePolicySwitches = components["schemas"]["ImagePolicySwitches"];

export type TenantImageSwitches = Required<
  Pick<
    TenantImagePolicy,
    | "build_before_approval"
    | "secret_scan_scope"
    | "verification_mode"
    | "require_tenant_image_verification"
    | "blocked_runtime_action"
    | "blocked_runtime_grace_hours"
    | "upgrade_when_image_not_ready"
    | "revision_rollout"
  >
>;

export type VerificationMode = TenantImageSwitches["verification_mode"];
export type SecretScanScope = TenantImageSwitches["secret_scan_scope"];
export type BlockedRuntimeAction = TenantImageSwitches["blocked_runtime_action"];
export type UpgradeWhenImageNotReady = TenantImageSwitches["upgrade_when_image_not_ready"];
export type RevisionRollout = TenantImageSwitches["revision_rollout"];

export const VERIFICATION_MODES = [
  "never",
  "first_build_per_revision",
  "every_build",
] as const satisfies readonly VerificationMode[];

const VERIFICATION_MODE_RANK: Record<VerificationMode, number> = {
  never: 0,
  first_build_per_revision: 1,
  every_build: 2,
};
export const SECRET_SCAN_SCOPES = [
  "files_env_run",
  "files_only",
] as const satisfies readonly SecretScanScope[];
export const BLOCKED_RUNTIME_ACTIONS = [
  "fallback",
  "stay",
] as const satisfies readonly BlockedRuntimeAction[];
export const UPGRADE_WHEN_NOT_READY = [
  "error",
  "wait",
] as const satisfies readonly UpgradeWhenImageNotReady[];
export const REVISION_ROLLOUTS = [
  "on_next_start",
  "when_idle",
] as const satisfies readonly RevisionRollout[];

export const GRACE_HOURS_RANGE = [1, 720] as const;

export function verificationAllowed(mode: VerificationMode, floor: VerificationMode): boolean {
  return VERIFICATION_MODE_RANK[mode] >= VERIFICATION_MODE_RANK[floor];
}

export function maxGraceHours(floor: ImagePolicySwitchFloor): number {
  return Math.min(GRACE_HOURS_RANGE[1], floor.blocked_runtime_max_grace_hours);
}

export function graceHoursValid(hours: number, floor: ImagePolicySwitchFloor): boolean {
  return Number.isInteger(hours) && hours >= GRACE_HOURS_RANGE[0] && hours <= maxGraceHours(floor);
}

export function switchesOf(v: TenantImagePolicyView): TenantImageSwitches {
  return {
    build_before_approval: v.build_before_approval,
    secret_scan_scope: v.secret_scan_scope,
    verification_mode: v.verification_mode,
    require_tenant_image_verification: v.require_tenant_image_verification,
    blocked_runtime_action: v.blocked_runtime_action,
    blocked_runtime_grace_hours: v.blocked_runtime_grace_hours,
    upgrade_when_image_not_ready: v.upgrade_when_image_not_ready,
    revision_rollout: v.revision_rollout,
  };
}

export function switchesEqual(a: TenantImageSwitches, b: TenantImageSwitches): boolean {
  return (
    a.build_before_approval === b.build_before_approval &&
    a.secret_scan_scope === b.secret_scan_scope &&
    a.verification_mode === b.verification_mode &&
    a.require_tenant_image_verification === b.require_tenant_image_verification &&
    a.blocked_runtime_action === b.blocked_runtime_action &&
    Object.is(a.blocked_runtime_grace_hours, b.blocked_runtime_grace_hours) &&
    a.upgrade_when_image_not_ready === b.upgrade_when_image_not_ready &&
    a.revision_rollout === b.revision_rollout
  );
}

export function clampSwitchesToFloor<T extends TenantImageSwitches>(
  s: T,
  floor: ImagePolicySwitchFloor,
): T {
  return {
    ...s,
    verification_mode: verificationAllowed(s.verification_mode, floor.verification_min_mode)
      ? s.verification_mode
      : floor.verification_min_mode,
    blocked_runtime_action:
      s.blocked_runtime_action === "stay" && !floor.allow_blocked_runtime_stay
        ? "fallback"
        : s.blocked_runtime_action,
    blocked_runtime_grace_hours: Math.max(
      GRACE_HOURS_RANGE[0],
      Math.min(s.blocked_runtime_grace_hours, maxGraceHours(floor)),
    ),
  };
}
