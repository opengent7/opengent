import type { components } from "@opengent/sdk";

export function secondsToHours(seconds: number): number {
  return seconds / 3600;
}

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

export function formatSpeed(tokensPerSecond: number, locale: string): string {
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: 1 }).format(tokensPerSecond)} tokens/s`;
}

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

export function cacheHitRate(
  input: number | undefined,
  cacheRead: number | undefined,
  cacheWrite: number | undefined,
): number | null {
  const read = cacheRead ?? 0;
  const denom = (input ?? 0) + read + (cacheWrite ?? 0);
  if (denom <= 0) return null;
  return read / denom;
}

export function formatPercent(ratio: number, locale: string): string {
  return new Intl.NumberFormat(locale, {
    style: "percent",
    maximumFractionDigits: 1,
  }).format(ratio);
}

export function formatHourBucket(iso: string, locale: string, timeZone: string): string {
  return new Intl.DateTimeFormat(locale, {
    month: "numeric",
    day: "numeric",
    hour: "2-digit",
    hourCycle: "h23",
    timeZone,
  }).format(new Date(iso));
}
