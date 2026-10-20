import { z } from "zod";

import { isValidTimeZone } from "~/lib/timezones";

export const GROUP_BY = [
  "project",
  "member",
  "instance",
  "target",
  "instance_class",
  "target_scope",
] as const;

export const usageSearch = z.object({
  group_by: z.enum(GROUP_BY).catch("project").default("project"),
  from: z.string().optional().catch(undefined),
  to: z.string().optional().catch(undefined),
  tz: z.string().refine(isValidTimeZone).optional().catch(undefined),
  project_id: z.string().optional().catch(undefined),
});

export type UsageSearch = z.infer<typeof usageSearch>;
export type UsageFilters = UsageSearch & { from: string; to: string; tz: string };

/** 最近 30 个自然日（含今天），日历运算避免夏令时和浏览器时区影响。 */
export function defaultUsageRange(timeZone: string, now = new Date()) {
  const parts = new Intl.DateTimeFormat("en-CA", {
    timeZone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  }).formatToParts(now);
  const part = (type: Intl.DateTimeFormatPartTypes) =>
    parts.find((item) => item.type === type)!.value;
  const to = `${part("year")}-${part("month")}-${part("day")}`;
  const start = new Date(`${to}T00:00:00Z`);
  start.setUTCDate(start.getUTCDate() - 29);
  return { from: start.toISOString().slice(0, 10), to };
}

/** 接口按自然日计算，允许最多 366 天（含两端）。 */
export function validUsageRange(from: string, to: string): boolean {
  if (!z.iso.date().safeParse(from).success || !z.iso.date().safeParse(to).success) return false;
  const days = (Date.parse(to) - Date.parse(from)) / 86_400_000;
  return days >= 0 && days < 366;
}
