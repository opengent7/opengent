export const RANGES = ["24h", "7d", "30d", "all"] as const;
export type AuditRange = (typeof RANGES)[number];

const HOURS: Record<Exclude<AuditRange, "all">, number> = {
  "24h": 24,
  "7d": 24 * 7,
  "30d": 24 * 30,
};

/** 时间范围 → since（RFC 3339）；all 不限制。 */
export function sinceOf(range: AuditRange, now: Date = new Date()): string | undefined {
  if (range === "all") return undefined;
  return new Date(now.getTime() - HOURS[range] * 3600_000).toISOString();
}
