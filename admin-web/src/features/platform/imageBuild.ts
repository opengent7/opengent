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
