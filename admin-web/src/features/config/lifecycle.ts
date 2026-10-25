import type { components } from "@opengent/sdk";

export type LifecycleSettings = components["schemas"]["LifecycleSettings"];
export type LifecycleField = keyof Required<LifecycleSettings>;

/** 表单字段与取值范围（与 openapi.yaml 的 LifecycleSettings 一致）；unit 决定输入单位。 */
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
  /** off：0 表示关闭，其余取值在 min – max 之间。 */
  kind: "idle" | "number" | "bool" | "days" | "off";
  min?: number;
  max?: number;
}[];

/** 项目管理员可以在项目层设置的字段（D-029）。 */
export const PROJECT_ADMIN_FIELDS: LifecycleField[] = [
  "idle_timeout_minutes",
  "keep_awake_max_hours",
  "member_adjustable",
];

/** 回收提醒最多 5 个时间点，每个 1 – 90 天（与服务端 LifecycleSettings.Validate 一致）。 */
export const MAX_NOTICE_DAYS = 5;
export const NOTICE_DAY_RANGE = [1, 90] as const;

/** "7, 1" ↔ [7, 1]；无效项返回 null。 */
export function parseDays(text: string): number[] | null {
  const parts = text.split(/[,，\s]+/).filter(Boolean);
  const out = parts.map(Number);
  const [lo, hi] = NOTICE_DAY_RANGE;
  return out.length <= MAX_NOTICE_DAYS &&
    out.every((n) => Number.isInteger(n) && n >= lo && n <= hi)
    ? out
    : null;
}

/** 校验一个字段的值；返回错误键或 null。 */
export function fieldError(
  field: (typeof LIFECYCLE_FIELDS)[number],
  value: unknown,
): "range" | "days" | null {
  if (field.kind === "bool") return null;
  if (field.kind === "days") return Array.isArray(value) ? null : "days";
  const n = value as number;
  if (!Number.isInteger(n)) return "range";
  if ((field.kind === "idle" || field.kind === "off") && n === 0) return null;
  return n < (field.min ?? 0) || n > (field.max ?? Infinity) ? "range" : null;
}
