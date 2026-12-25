import type { components } from "@opengent/sdk";

const MAX_USAGE_FORMATTER_CACHE = 64;
const usageNumberFormatCache = new Map<string, Intl.NumberFormat>();
const usageDateTimeFormatCache = new Map<string, Intl.DateTimeFormat>();

function getCached<T>(cache: Map<string, T>, key: string, create: () => T): T {
  const existing = cache.get(key);
  if (existing !== undefined) return existing;
  const created = create();
  if (cache.size >= MAX_USAGE_FORMATTER_CACHE) {
    const oldest = cache.keys().next().value;
    if (oldest !== undefined) cache.delete(oldest);
  }
  cache.set(key, created);
  return created;
}

function getUsageNumberFormatter(
  locale: string,
  cacheKey: string,
  options: Intl.NumberFormatOptions,
): Intl.NumberFormat {
  return getCached(
    usageNumberFormatCache,
    `${locale}\u0000${cacheKey}`,
    () => new Intl.NumberFormat(locale, options),
  );
}

function getUsageDateTimeFormatter(
  locale: string,
  cacheKey: string,
  options: Intl.DateTimeFormatOptions,
): Intl.DateTimeFormat {
  return getCached(
    usageDateTimeFormatCache,
    `${locale}\u0000${cacheKey}`,
    () => new Intl.DateTimeFormat(locale, options),
  );
}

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
    return getUsageNumberFormatter(locale, "usd", {
      style: "currency",
      currency: "USD",
      maximumFractionDigits: 6,
    }).format(value);
  } catch {
    return `USD ${getUsageNumberFormatter(locale, "dec6", {
      maximumFractionDigits: 6,
    }).format(value)}`;
  }
}

export function formatDuration(ms: number, locale: string): string {
  if (ms < 1000) {
    return getUsageNumberFormatter(locale, "ms", {
      style: "unit",
      unit: "millisecond",
      unitDisplay: "short",
      maximumFractionDigits: 0,
    }).format(ms);
  }
  return getUsageNumberFormatter(locale, "s", {
    style: "unit",
    unit: "second",
    unitDisplay: "short",
    maximumFractionDigits: 2,
  }).format(ms / 1000);
}

export function formatSpeed(tokensPerSecond: number, locale: string): string {
  return `${getUsageNumberFormatter(locale, "speed", { maximumFractionDigits: 1 }).format(tokensPerSecond)} tokens/s`;
}

export function formatRequestTime(iso: string, locale: string, timeZone: string): string {
  return getUsageDateTimeFormatter(locale, `req\u0000${timeZone}`, {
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
  return getUsageNumberFormatter(locale, "pct", {
    style: "percent",
    maximumFractionDigits: 1,
  }).format(ratio);
}

export function formatHourBucket(iso: string, locale: string, timeZone: string): string {
  return getUsageDateTimeFormatter(locale, `hour\u0000${timeZone}`, {
    month: "numeric",
    day: "numeric",
    hour: "2-digit",
    hourCycle: "h23",
    timeZone,
  }).format(new Date(iso));
}
