import type { components } from "@opengent/sdk";

import type { TenantImagePolicy, TenantImagePolicyView } from "~/features/custom-images/api";

export type ImagePolicySwitchFloor = components["schemas"]["ImagePolicySwitchFloor"];
export type ImagePolicySwitches = components["schemas"]["ImagePolicySwitches"];

/** 租户镜像开关（2026-10-24）：保存时与扫描策略一起提交（接口中可省略，这里总是带上当前值）。 */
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

/** 在线验证频率，从宽松到严格（与服务端 verificationModeRank 一致）。 */
export const VERIFICATION_MODES = [
  "never",
  "first_build_per_revision",
  "every_build",
] as const satisfies readonly VerificationMode[];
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

/** 回退等待时长的取值范围（小时，与服务端校验一致）；实际上限还受平台 `blocked_runtime_max_grace_hours` 限制。 */
export const GRACE_HOURS_RANGE = [1, 720] as const;

/** 在线验证频率是否不比平台下限宽松。 */
export function verificationAllowed(mode: VerificationMode, floor: VerificationMode): boolean {
  return VERIFICATION_MODES.indexOf(mode) >= VERIFICATION_MODES.indexOf(floor);
}

/** 租户可设置的最长等待时长：取接口范围与平台上限中较小的一方。 */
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

/**
 * 把租户开关收紧到平台限制（与服务端 checkSwitchFloor 对应）：平台在租户保存之后提高下限时，表单以收紧后的值为起点，
 * 否则保存会被拒绝（INVALID_ARGUMENT）。
 */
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
