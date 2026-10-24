import type { components } from "@opengent/sdk";

type Settings = components["schemas"]["ImageBuildSettings"];

/** 镜像构建设置中的整数限额（都必须为正整数，与服务端 ImageBuildSettings.Validate 一致）。 */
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

/**
 * 客户端校验（服务端同样校验并返回 INVALID_ARGUMENT）：限额为正整数；整次构建超时不短于构建步骤超时；至少一个架构。
 */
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

/** 镜像开关（2026-10-24）：接口中可省略，服务端总是返回；旧数据缺少时按服务端默认值显示，保存时总是带上。 */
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

/** 补齐镜像开关的默认值（与服务端 domain.DefaultImageBuildSettings 一致）。 */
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

/** 镜像开关中的整数范围（闭区间，与服务端校验一致）。 */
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

/** 超出范围的镜像开关整数项 → 允许的范围（用于提示）。 */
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

/** 跨租户构建队列的状态筛选：两个分组与单个状态；分组展开为 `status` 的多个取值（接口可重复）。 */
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

/** 筛选值 → 接口的 `status` 参数（undefined 表示不过滤）。 */
export function buildStatusParam(f: BuildStatusFilter | undefined): ImageBuildStatus[] | undefined {
  if (!f) return undefined;
  if (f in BUILD_STATUS_GROUPS) return [...BUILD_STATUS_GROUPS[f as BuildStatusGroup]];
  return [f as ImageBuildStatus];
}
