import type { components } from "@opengent/sdk";

/** 秒转换为小时；保持精度，由界面的本地化数字格式统一舍入。 */
export function secondsToHours(seconds: number): number {
  return seconds / 3600;
}

/** 存储、快照与镜像存储已经是 GiB-hours；运行、vCPU 与内存的秒换算为小时，镜像构建的秒换算为分钟（与构建分钟配额一致）。 */
export function usageDisplayMetrics(metrics: components["schemas"]["UsageMetrics"]) {
  return {
    running: secondsToHours(metrics.instance_running_seconds),
    vcpu: secondsToHours(metrics.vcpu_seconds),
    memory: secondsToHours(metrics.memory_gib_seconds),
    storage: metrics.storage_gib_hours,
    wakes: metrics.wake_count,
    snapshots: metrics.snapshot_storage_gib_hours,
    imageBuild: metrics.image_build_seconds / 60,
    imageStorage: metrics.image_storage_gib_hours,
  };
}

/** 金额是十进制字符串，统一按美元格式化。 */
export function formatCurrency(amount: string, locale: string): string {
  const value = Number(amount);
  if (!Number.isFinite(value)) return `USD ${amount}`;
  try {
    return new Intl.NumberFormat(locale, {
      style: "currency",
      currency: "USD",
      maximumFractionDigits: 6,
    }).format(value);
  } catch {
    return `USD ${new Intl.NumberFormat(locale, { maximumFractionDigits: 6 }).format(value)}`;
  }
}

/** 毫秒耗时：1 秒以内显示毫秒，否则显示秒（最多两位小数）。 */
export function formatDuration(ms: number, locale: string): string {
  if (ms < 1000) {
    return new Intl.NumberFormat(locale, {
      style: "unit",
      unit: "millisecond",
      unitDisplay: "short",
      maximumFractionDigits: 0,
    }).format(ms);
  }
  return new Intl.NumberFormat(locale, {
    style: "unit",
    unit: "second",
    unitDisplay: "short",
    maximumFractionDigits: 2,
  }).format(ms / 1000);
}

/** 输出速度（tokens/s），保留一位小数。 */
export function formatSpeed(tokensPerSecond: number, locale: string): string {
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: 1 }).format(tokensPerSecond)} tokens/s`;
}

/** 请求时间：按统计时区显示到秒（24 小时制）。 */
export function formatRequestTime(iso: string, locale: string, timeZone: string): string {
  return new Intl.DateTimeFormat(locale, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hourCycle: "h23",
    timeZone,
  }).format(new Date(iso));
}
