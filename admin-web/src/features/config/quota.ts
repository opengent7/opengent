import type { components } from "@opengent/sdk";

export type QuotaLimits = components["schemas"]["QuotaLimits"];
export type QuotaUsage = components["schemas"]["QuotaUsage"];
export type QuotaKey = keyof Required<QuotaLimits>;

export const QUOTA_KEYS: QuotaKey[] = [
  "instances",
  "running_instances",
  "cpu_cores",
  "memory_gib",
  "storage_gib",
];

export const PROJECT_QUOTA_KEYS: QuotaKey[] = [...QUOTA_KEYS, "custom_images"];

const GiB = 1024 ** 3;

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

export function ratio(usage: number, limit: number | undefined): number | null {
  if (limit === undefined || limit === null) return null;
  if (limit === 0) return usage > 0 ? 1 : 0;
  return Math.min(1, usage / limit);
}
