import type { components } from "@opengent/sdk";

type Settings = components["schemas"]["ImageBuildSettings"];

export const IMAGE_BUILD_LIMITS = [
  "max_concurrent_per_tenant",
  "build_timeout_minutes",
  "total_timeout_minutes",
  "cpu_cores",
  "memory_gib",
  "disk_gib",
  "max_added_gib",
  "log_mib",
  "log_retention_days",
] as const satisfies readonly (keyof Settings)[];
export type ImageBuildLimit = (typeof IMAGE_BUILD_LIMITS)[number];

export const IMAGE_BUILD_PLATFORMS = [
  "linux/amd64",
  "linux/arm64",
] as const satisfies readonly Settings["platforms"][number][];

export type ImageBuildSettingsError = "positive" | "totalShorter" | "platforms";

export function imageBuildSettingsErrors(
  v: Settings,
): Partial<Record<ImageBuildLimit | "platforms", ImageBuildSettingsError>> {
  const out: Partial<Record<ImageBuildLimit | "platforms", ImageBuildSettingsError>> = {};
  for (const k of IMAGE_BUILD_LIMITS) {
    if (!Number.isInteger(v[k]) || v[k] < 1) out[k] = "positive";
  }
  if (!out.total_timeout_minutes && !out.build_timeout_minutes) {
    if (v.total_timeout_minutes < v.build_timeout_minutes)
      out.total_timeout_minutes = "totalShorter";
  }
  if (v.platforms.length === 0) out.platforms = "platforms";
  return out;
}

export type NodeImageGC = components["schemas"]["NodeImageGCSettings"];

export type ImageBuildSettingsForm = Settings &
  Required<
    Pick<
      Settings,
      | "verification_min_mode"
      | "allow_blocked_runtime_stay"
      | "blocked_runtime_max_grace_hours"
      | "super_admin_tenant_image_access"
      | "audit_registry_tokens"
      | "notify_existing_k8s_warnings"
      | "node_image_gc"
    >
  >;

export const NODE_IMAGE_GC_DEFAULTS: NodeImageGC = {
  min_idle_minutes: 60,
  max_idle_hours: 168,
  max_cache_gib: 20,
  rootfs_unreferenced_hours: 24,
};

export function withSwitchDefaults(s: Settings): ImageBuildSettingsForm {
  return {
    ...s,
    verification_min_mode: s.verification_min_mode ?? "first_build_per_revision",
    allow_blocked_runtime_stay: s.allow_blocked_runtime_stay ?? false,
    blocked_runtime_max_grace_hours: s.blocked_runtime_max_grace_hours ?? 24,
    super_admin_tenant_image_access: s.super_admin_tenant_image_access ?? "full",
    audit_registry_tokens: s.audit_registry_tokens ?? false,
    notify_existing_k8s_warnings: s.notify_existing_k8s_warnings ?? false,
    node_image_gc: { ...NODE_IMAGE_GC_DEFAULTS, ...s.node_image_gc },
  };
}

export const MAX_GRACE_HOURS_RANGE = [1, 720] as const;
export const NODE_IMAGE_GC_RANGES = {
  min_idle_minutes: [1, 10080],
  max_idle_hours: [1, 8760],
  max_cache_gib: [1, 10240],
  rootfs_unreferenced_hours: [1, 8760],
} as const satisfies Record<keyof NodeImageGC, readonly [number, number]>;
export const NODE_IMAGE_GC_FIELDS = Object.keys(NODE_IMAGE_GC_RANGES) as (keyof NodeImageGC)[];

export type SwitchRangeField =
  | "blocked_runtime_max_grace_hours"
  | `node_image_gc.${keyof NodeImageGC}`;

function inRange(n: number, [min, max]: readonly [number, number]): boolean {
  return Number.isInteger(n) && n >= min && n <= max;
}

export function switchRangeErrors(
  v: ImageBuildSettingsForm,
): Partial<Record<SwitchRangeField, readonly [number, number]>> {
  const out: Partial<Record<SwitchRangeField, readonly [number, number]>> = {};
  if (!inRange(v.blocked_runtime_max_grace_hours, MAX_GRACE_HOURS_RANGE))
    out.blocked_runtime_max_grace_hours = MAX_GRACE_HOURS_RANGE;
  for (const k of NODE_IMAGE_GC_FIELDS) {
    if (!inRange(v.node_image_gc[k], NODE_IMAGE_GC_RANGES[k]))
      out[`node_image_gc.${k}`] = NODE_IMAGE_GC_RANGES[k];
  }
  return out;
}

export type PlatformImageBuild = components["schemas"]["PlatformImageBuild"];
export type ImageBuildStatus = PlatformImageBuild["status"];

export const BUILD_STATUS_GROUPS = {
  active: ["queued", "preparing", "building", "scanning", "publishing", "verifying"],
  unsuccessful: ["failed", "rejected", "cancelled"],
} as const satisfies Record<string, readonly ImageBuildStatus[]>;
export type BuildStatusGroup = keyof typeof BUILD_STATUS_GROUPS;

export const IMAGE_BUILD_STATUSES = [
  "queued",
  "preparing",
  "building",
  "scanning",
  "publishing",
  "verifying",
  "built",
  "succeeded",
  "failed",
  "rejected",
  "cancelled",
  "pruned",
] as const satisfies readonly ImageBuildStatus[];

export const BUILD_STATUS_FILTERS = [
  ...(Object.keys(BUILD_STATUS_GROUPS) as BuildStatusGroup[]),
  ...IMAGE_BUILD_STATUSES,
] as const;
export type BuildStatusFilter = (typeof BUILD_STATUS_FILTERS)[number];

export function buildStatusParam(f: BuildStatusFilter | undefined): ImageBuildStatus[] | undefined {
  if (!f) return undefined;
  if (f in BUILD_STATUS_GROUPS) return [...BUILD_STATUS_GROUPS[f as BuildStatusGroup]];
  return [f as ImageBuildStatus];
}
