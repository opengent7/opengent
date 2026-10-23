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
