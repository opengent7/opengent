import { z } from "zod";

import { isValidTimeZone } from "~/lib/timezones";

export const GROUP_BY = [
  "project",
  "member",
  "instance",
  "target",
  "instance_class",
  "target_scope",
  "custom_image",
] as const;

export const USAGE_VIEWS = ["resources", "llm"] as const;
export const LLM_VIEWS = ["report", "requests", "backend_costs"] as const;
export const LLM_REQUEST_STATUSES = ["succeeded", "failed", "denied", "aborted"] as const;
export const LLM_GRANULARITIES = ["day", "hour"] as const;
export const LLM_ERROR_CLASSES = [
  "denied",
  "bad_request",
  "upstream_http",
  "upstream_unreachable",
  "upstream_stream",
  "client_aborted",
  "internal",
  "plugin_disabled",
  "loop_detected",
] as const;
export const LLM_GROUP_BY = [
  "member",
  "project",
  "provider",
  "model",
  "route_group",
  "day",
] as const;

export const usageSearch = z.object({
  view: z.enum(USAGE_VIEWS).catch("resources").default("resources"),
  llm_group_by: z.enum(LLM_GROUP_BY).catch("member").default("member"),
  group_by: z.enum(GROUP_BY).catch("project").default("project"),
  from: z.string().optional().catch(undefined),
  to: z.string().optional().catch(undefined),
  tz: z.string().refine(isValidTimeZone).optional().catch(undefined),
  project_id: z.string().optional().catch(undefined),
  cursor: z.string().optional().catch(undefined),
  llm_cursor: z.string().optional().catch(undefined),
  llm_view: z.enum(LLM_VIEWS).catch("report").default("report"),
  llm_granularity: z.enum(LLM_GRANULARITIES).optional().catch(undefined),
  llm_user: z.string().optional().catch(undefined),
  llm_model: z.string().optional().catch(undefined),
  llm_status: z.enum(LLM_REQUEST_STATUSES).optional().catch(undefined),
  llm_provider: z.string().optional().catch(undefined),
  llm_route_group: z.string().optional().catch(undefined),
  llm_virtual_key: z.string().optional().catch(undefined),
  llm_error_class: z.enum(LLM_ERROR_CLASSES).optional().catch(undefined),
  llm_retried: z.boolean().optional().catch(undefined),
  req_cursor: z.string().optional().catch(undefined),
  bc_provider: z.string().optional().catch(undefined),
  bc_cursor: z.string().optional().catch(undefined),
});

export type UsageSearch = z.infer<typeof usageSearch>;
export type UsageView = (typeof USAGE_VIEWS)[number];
export type LlmUsageGroupBy = (typeof LLM_GROUP_BY)[number];
export type LlmGranularity = (typeof LLM_GRANULARITIES)[number];
export type LlmErrorClass = (typeof LLM_ERROR_CLASSES)[number];
export type UsageFilters = Pick<UsageSearch, "group_by" | "project_id"> & {
  from: string;
  to: string;
  tz: string;
};
export type LlmUsageFilters = {
  from: string;
  to: string;
  tz: string;
  project_id?: string;
  granularity?: LlmGranularity;
};
export type LlmRequestStatus = (typeof LLM_REQUEST_STATUSES)[number];
export type LlmRequestFilters = Omit<LlmUsageFilters, "granularity"> & {
  user_id?: string;
  model?: string;
  status?: LlmRequestStatus;
  provider_id?: string;
  route_group_id?: string;
  virtual_key_id?: string;
  error_class?: LlmErrorClass;
  retried_only?: boolean;
};

export type UsageDatePreset = "today" | "7d" | "30d" | "this_month" | "last_month";

function datePartsInZone(timeZone: string, now = new Date()) {
  const parts = new Intl.DateTimeFormat("en-CA", {
    timeZone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  }).formatToParts(now);
  const part = (type: Intl.DateTimeFormatPartTypes) =>
    parts.find((item) => item.type === type)!.value;
  return {
    year: Number(part("year")),
    month: Number(part("month")),
    day: Number(part("day")),
    iso: `${part("year")}-${part("month")}-${part("day")}`,
  };
}

export function defaultUsageRange(timeZone: string, now = new Date()) {
  return usagePresetRange("30d", timeZone, now);
}

export function usagePresetRange(
  preset: UsageDatePreset,
  timeZone: string,
  now = new Date(),
): { from: string; to: string } {
  const today = datePartsInZone(timeZone, now);
  if (preset === "today") return { from: today.iso, to: today.iso };
  if (preset === "7d") {
    const start = new Date(`${today.iso}T00:00:00Z`);
    start.setUTCDate(start.getUTCDate() - 6);
    return { from: start.toISOString().slice(0, 10), to: today.iso };
  }
  if (preset === "30d") {
    const start = new Date(`${today.iso}T00:00:00Z`);
    start.setUTCDate(start.getUTCDate() - 29);
    return { from: start.toISOString().slice(0, 10), to: today.iso };
  }
  if (preset === "this_month") {
    const from = `${String(today.year).padStart(4, "0")}-${String(today.month).padStart(2, "0")}-01`;
    return { from, to: today.iso };
  }
  // last_month
  const firstOfThisMonth = new Date(Date.UTC(today.year, today.month - 1, 1));
  const lastOfPrevMonth = new Date(firstOfThisMonth.getTime() - 86_400_000);
  const firstOfPrevMonth = new Date(
    Date.UTC(lastOfPrevMonth.getUTCFullYear(), lastOfPrevMonth.getUTCMonth(), 1),
  );
  return {
    from: firstOfPrevMonth.toISOString().slice(0, 10),
    to: lastOfPrevMonth.toISOString().slice(0, 10),
  };
}

export function usageRangeDays(from: string, to: string): number {
  if (!validUsageRange(from, to)) return 0;
  return Math.floor((Date.parse(to) - Date.parse(from)) / 86_400_000) + 1;
}

export function validUsageRange(from: string, to: string): boolean {
  if (!z.iso.date().safeParse(from).success || !z.iso.date().safeParse(to).success) return false;
  const days = (Date.parse(to) - Date.parse(from)) / 86_400_000;
  return days >= 0 && days < 366;
}
