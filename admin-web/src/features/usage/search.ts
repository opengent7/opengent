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
/** 模型用量的子视图：汇总报表、请求明细与后端实际费用（第 202 项，只对租户管理员显示）。 */
export const LLM_VIEWS = ["report", "requests", "backend_costs"] as const;
export const LLM_REQUEST_STATUSES = ["succeeded", "failed", "denied", "aborted"] as const;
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
  /** 资源用量与模型用量报表各自的游标（page_token），筛选条件变化时清空。 */
  cursor: z.string().optional().catch(undefined),
  llm_cursor: z.string().optional().catch(undefined),
  /** 请求明细：子视图、成员 / 模型 / 状态筛选与游标（日期、时区、项目与报表共用）。 */
  llm_view: z.enum(LLM_VIEWS).catch("report").default("report"),
  llm_user: z.string().optional().catch(undefined),
  llm_model: z.string().optional().catch(undefined),
  llm_status: z.enum(LLM_REQUEST_STATUSES).optional().catch(undefined),
  req_cursor: z.string().optional().catch(undefined),
  /** 后端实际费用的游标（日期与报表共用，按 UTC 日期、最多 30 天）。 */
  bc_cursor: z.string().optional().catch(undefined),
});

export type UsageSearch = z.infer<typeof usageSearch>;
export type UsageView = (typeof USAGE_VIEWS)[number];
export type LlmUsageGroupBy = (typeof LLM_GROUP_BY)[number];
/** 资源用量报表的筛选参数（不含页面状态 view / llm_group_by 与游标；CSV 导出同样使用）。 */
export type UsageFilters = Omit<
  UsageSearch,
  | "view"
  | "llm_group_by"
  | "cursor"
  | "llm_cursor"
  | "llm_view"
  | "llm_user"
  | "llm_model"
  | "llm_status"
  | "req_cursor"
  | "bc_cursor"
> & {
  from: string;
  to: string;
  tz: string;
};
/** 模型用量接口共用的参数（`from`、`to`、`tz`、`project_id`）。 */
export type LlmUsageFilters = { from: string; to: string; tz: string; project_id?: string };
export type LlmRequestStatus = (typeof LLM_REQUEST_STATUSES)[number];
/** 请求明细的筛选参数（`user_id`、`model`、`status` 只用于明细）。 */
export type LlmRequestFilters = LlmUsageFilters & {
  user_id?: string;
  model?: string;
  status?: LlmRequestStatus;
};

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
