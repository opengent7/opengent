import type { components } from "@opengent/sdk";

/** 秒转换为小时；保持精度，由界面的本地化数字格式统一舍入。 */
export function secondsToHours(seconds: number): number {
  return seconds / 3600;
}

/** 存储与快照存储已经是 GiB-hours，只有前三个秒制指标需要换算。 */
export function usageDisplayMetrics(metrics: components["schemas"]["UsageMetrics"]) {
  return {
    running: secondsToHours(metrics.instance_running_seconds),
    vcpu: secondsToHours(metrics.vcpu_seconds),
    memory: secondsToHours(metrics.memory_gib_seconds),
    storage: metrics.storage_gib_hours,
    wakes: metrics.wake_count,
    snapshots: metrics.snapshot_storage_gib_hours,
  };
}
