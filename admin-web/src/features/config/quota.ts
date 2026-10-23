import type { components } from "@opengent/sdk";

export type QuotaLimits = components["schemas"]["QuotaLimits"];
export type QuotaUsage = components["schemas"]["QuotaUsage"];
export type QuotaKey = keyof Required<QuotaLimits>;

/** 租户、项目与成员共有的五项配额。 */
export const QUOTA_KEYS: QuotaKey[] = [
  "instances",
  "running_instances",
  "cpu_cores",
  "memory_gib",
  "storage_gib",
];

/** 项目配额另有项目自用镜像数（`custom_images`，成员配额不接受）。 */
export const PROJECT_QUOTA_KEYS: QuotaKey[] = [...QUOTA_KEYS, "custom_images"];

const GiB = 1024 ** 3;

/** 用量换算到配额的单位（核、GiB）。 */
export function usageOf(u: QuotaUsage, key: QuotaKey): number {
  switch (key) {
    case "instances":
      return u.instances;
    case "running_instances":
      return u.running_instances;
    case "cpu_cores":
      return u.cpu_millis / 1000;
    case "memory_gib":
      return u.memory_bytes / GiB;
    case "storage_gib":
      return u.disk_bytes / GiB;
    case "custom_images":
      return u.custom_images ?? 0;
  }
}

/** 用量占上限的比例（0–1，上限未设置时为 null）。 */
export function ratio(usage: number, limit: number | undefined): number | null {
  if (limit === undefined || limit === null) return null;
  if (limit === 0) return usage > 0 ? 1 : 0;
  return Math.min(1, usage / limit);
}
