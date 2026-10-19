import { queryOptions } from "@tanstack/react-query";

import { api, ApiError } from "~/api/client";
import { downloadFilename, saveDownload } from "~/features/usage/download";
import type { UsageFilters } from "~/features/usage/search";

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
