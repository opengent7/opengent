import { formatIsoDateParts } from "~/lib/format";
import {
  defineSearchSchema,
  type InferSearch,
  isValidIsoDate,
  parseBoolean,
  parseEnum,
  parseOptionalString,
  parseRefinedString,
} from "~/lib/searchParams";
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

export const usageSearch = defineSearchSchema((raw) => ({
  view: parseEnum(USAGE_VIEWS, raw.view, "resources"),
  llm_group_by: parseEnum(LLM_GROUP_BY, raw.llm_group_by, "member"),
  group_by: parseEnum(GROUP_BY, raw.group_by, "project"),
  from: parseOptionalString(raw.from),
  to: parseOptionalString(raw.to),
  tz: parseRefinedString(raw.tz, isValidTimeZone),
  project_id: parseOptionalString(raw.project_id),
  cursor: parseOptionalString(raw.cursor),
  llm_cursor: parseOptionalString(raw.llm_cursor),
  llm_view: parseEnum(LLM_VIEWS, raw.llm_view, "report"),
  llm_granularity: parseEnum(LLM_GRANULARITIES, raw.llm_granularity),
  llm_user: parseOptionalString(raw.llm_user),
  llm_model: parseOptionalString(raw.llm_model),
  llm_status: parseEnum(LLM_REQUEST_STATUSES, raw.llm_status),
  llm_provider: parseOptionalString(raw.llm_provider),
  llm_route_group: parseOptionalString(raw.llm_route_group),
  llm_virtual_key: parseOptionalString(raw.llm_virtual_key),
  llm_error_class: parseEnum(LLM_ERROR_CLASSES, raw.llm_error_class),
  llm_retried: parseBoolean(raw.llm_retried),
  req_cursor: parseOptionalString(raw.req_cursor),
  bc_provider: parseOptionalString(raw.bc_provider),
  bc_cursor: parseOptionalString(raw.bc_cursor),
}));

export type UsageSearch = InferSearch<typeof usageSearch>;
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
  return formatIsoDateParts(now, timeZone);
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
  if (!isValidIsoDate(from) || !isValidIsoDate(to)) {
    return false;
  }
  const days = (Date.parse(to) - Date.parse(from)) / 86_400_000;
  return days >= 0 && days < 366;
}
