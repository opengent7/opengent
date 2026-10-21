import { queryOptions } from "@tanstack/react-query";

import { api, ApiError } from "~/api/client";
import { downloadFilename, saveDownload } from "~/features/usage/download";
import type { LlmUsageFilters, LlmUsageGroupBy, UsageFilters } from "~/features/usage/search";

export const usageKeys = {
  all: (tenantId: string) => [tenantId, "usage"] as const,
  report: (tenantId: string, filters: UsageFilters) =>
    [...usageKeys.all(tenantId), "report", filters] as const,
};

export const usageReportQuery = (tenantId: string, filters: UsageFilters) =>
  queryOptions({
    queryKey: usageKeys.report(tenantId, filters),
    queryFn: ({ signal }) =>
      api.usage.getReport({
        query: filters,
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
  });

export const llmUsageKeys = {
  all: (tenantId: string) => [tenantId, "llm-usage"] as const,
  overview: (tenantId: string, filters: LlmUsageFilters) =>
    [...llmUsageKeys.all(tenantId), "overview", filters] as const,
  report: (tenantId: string, filters: LlmUsageFilters, groupBy: LlmUsageGroupBy) =>
    [...llmUsageKeys.all(tenantId), "report", groupBy, filters] as const,
};

export const llmUsageOverviewQuery = (tenantId: string, filters: LlmUsageFilters) =>
  queryOptions({
    queryKey: llmUsageKeys.overview(tenantId, filters),
    queryFn: ({ signal }) =>
      api.llmUsage.getOverview({
        query: filters,
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
  });

export const llmUsageReportQuery = (
  tenantId: string,
  filters: LlmUsageFilters,
  groupBy: LlmUsageGroupBy,
) =>
  queryOptions({
    queryKey: llmUsageKeys.report(tenantId, filters, groupBy),
    queryFn: ({ signal }) =>
      api.llmUsage.getReport({
        query: { ...filters, group_by: groupBy },
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
  });

/** raw 保留 SDK 的认证、租户、Cookie、401 刷新和错误映射，按 Blob 读取 LLM CSV。 */
export async function exportLlmUsageReport(
  tenantId: string,
  filters: LlmUsageFilters,
  groupBy: LlmUsageGroupBy,
): Promise<void> {
  const { data, error, response } = await api.raw.GET("/usage/llm/report/export", {
    params: { query: { ...filters, group_by: groupBy }, header: { "X-OpenGent-Tenant": tenantId } },
    parseAs: "blob",
  });
  if (!response.ok || error !== undefined) throw await ApiError.fromResponse(response, error);
  if (!data) throw await ApiError.fromResponse(response);
  saveDownload(
    data,
    downloadFilename(
      response.headers.get("Content-Disposition"),
      `llm-usage-${filters.from}-${filters.to}.csv`,
    ),
  );
}

/** raw 保留 SDK 的认证、租户、Cookie、401 刷新和错误映射，按 Blob 读取 CSV。 */
export async function exportUsageReport(tenantId: string, filters: UsageFilters): Promise<void> {
  const { data, error, response } = await api.raw.GET("/usage/report/export", {
    params: { query: filters, header: { "X-OpenGent-Tenant": tenantId } },
    parseAs: "blob",
  });
  if (!response.ok || error !== undefined) throw await ApiError.fromResponse(response, error);
  if (!data) throw await ApiError.fromResponse(response);
  saveDownload(
    data,
    downloadFilename(
      response.headers.get("Content-Disposition"),
      `usage-${filters.from}-${filters.to}.csv`,
    ),
  );
}
