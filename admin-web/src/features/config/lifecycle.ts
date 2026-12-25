import type { components } from "@opengent/sdk";

export type LifecycleSettings = components["schemas"]["LifecycleSettings"];
export type LifecycleField = keyof Required<LifecycleSettings>;

export const LIFECYCLE_FIELDS = [
  { key: "idle_timeout_minutes", kind: "idle", min: 10, max: 43_200 },
  { key: "member_adjustable", kind: "bool" },
  { key: "keep_awake_max_hours", kind: "number", min: 1, max: 49 },
  { key: "pending_approval_hold_minutes", kind: "number", min: 0, max: 10080 },
  { key: "hibernate_grace_seconds", kind: "number", min: 10, max: 600 },
  { key: "member_pin_allowed", kind: "bool" },
  { key: "deletion_grace_hours", kind: "number", min: 0, max: 720 },
  { key: "reclaim_after_days", kind: "number", min: 1, max: 3650 },
  { key: "reclaim_notice_days", kind: "days" },
  { key: "snapshot_on_reclaim", kind: "bool" },
  { key: "archive_retention_days", kind: "number", min: 1, max: 3650 },
  { key: "snapshot_interval_hours", kind: "off", min: 6, max: 720 },
  { key: "snapshot_retain", kind: "number", min: 1, max: 30 },
] satisfies {
  key: LifecycleField;
  kind: "idle" | "number" | "bool" | "days" | "off";
  min?: number;
  max?: number;
}[];

export const PLATFORM_LIFECYCLE_DEFAULTS: Required<LifecycleSettings> = {
  idle_timeout_minutes: 120,
  member_adjustable: true,
  keep_awake_max_hours: 49,
  pending_approval_hold_minutes: 0,
  hibernate_grace_seconds: 60,
  member_pin_allowed: false,
  deletion_grace_hours: 0,
  reclaim_after_days: 30,
  reclaim_notice_days: [7, 1],
  snapshot_on_reclaim: true,
  archive_retention_days: 30,
  snapshot_interval_hours: 0,
  snapshot_retain: 7,
};

export const PROJECT_ADMIN_FIELDS: LifecycleField[] = [
  "idle_timeout_minutes",
  "keep_awake_max_hours",
  "member_adjustable",
];

export const MAX_NOTICE_DAYS = 5;
export const NOTICE_DAY_RANGE = [1, 90] as const;

export function parseDays(text: string): number[] | null {
  const parts = text.split(/[,，\s]+/).filter(Boolean);
  const out = parts.map(Number);
  const [lo, hi] = NOTICE_DAY_RANGE;
  return out.length <= MAX_NOTICE_DAYS &&
    out.every((n) => Number.isInteger(n) && n >= lo && n <= hi)
    ? out
    : null;
}

export function formatLifecycleValue(
  key: LifecycleField,
  value: unknown,
  label: (key: "yes" | "no" | "never" | "off") => string,
): string {
  if (typeof value === "boolean") return label(value ? "yes" : "no");
  if (Array.isArray(value)) return value.join(", ");
  if (key === "idle_timeout_minutes" && value === 0) return label("never");
  if (key === "snapshot_interval_hours" && value === 0) return label("off");
  return String(value);
}

export function fieldError(
  field: (typeof LIFECYCLE_FIELDS)[number],
  value: unknown,
  bounds?: Partial<Record<LifecycleField, unknown>>,
): "range" | "days" | "aboveUpper" | null {
  if (field.kind === "bool") {
    if (
      field.key === "member_adjustable" &&
      bounds?.member_adjustable === false &&
      value === true
    ) {
      return "aboveUpper";
    }
    return null;
  }
  if (field.kind === "days") return Array.isArray(value) ? null : "days";
  const n = value as number;
  if (!Number.isInteger(n)) return "range";
  if ((field.kind === "idle" || field.kind === "off") && n === 0) {
    if (
      field.key === "idle_timeout_minutes" &&
      typeof bounds?.idle_timeout_minutes === "number" &&
      bounds.idle_timeout_minutes > 0
    ) {
      return "aboveUpper";
    }
    return null;
  }
  if (n < (field.min ?? 0) || n > (field.max ?? Infinity)) return "range";
  if (
    field.key === "idle_timeout_minutes" &&
    typeof bounds?.idle_timeout_minutes === "number" &&
    bounds.idle_timeout_minutes > 0 &&
    n > bounds.idle_timeout_minutes
  ) {
    return "aboveUpper";
  }
  if (
    field.key === "keep_awake_max_hours" &&
    typeof bounds?.keep_awake_max_hours === "number" &&
    n > bounds.keep_awake_max_hours
  ) {
    return "aboveUpper";
  }
  return null;
}
