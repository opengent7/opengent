import { queryOptions } from "@tanstack/react-query";

import { api, ApiError } from "~/api/client";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { meKeys } from "~/features/auth/api";
import { tenantKeys } from "~/features/tenants/api";
import { downloadFilename, saveDownload } from "~/features/usage/download";
import type {
  LlmRequestFilters,
  LlmUsageFilters,
  LlmUsageGroupBy,
  UsageFilters,
} from "~/features/usage/search";

export const usageKeys = {
  all: (tenantId: string) => [...tenantKeys.all(tenantId), "usage"] as const,
  report: (tenantId: string, filters: UsageFilters, cursor?: string) =>
    [...usageKeys.all(tenantId), "report", filters, cursor] as const,
};

export const USAGE_PAGE_SIZE = 50;

export const usageReportQuery = (tenantId: string, filters: UsageFilters, cursor?: string) =>
  queryOptions({
    queryKey: usageKeys.report(tenantId, filters, cursor),
    placeholderData: keepPreviousPage(tenantKeys.all(tenantId)),
    queryFn: ({ signal }) =>
      api.usage.getReport({
        query: { ...filters, page_size: USAGE_PAGE_SIZE, page_token: cursor },
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const llmUsageKeys = {
  all: (tenantId: string) => [...tenantKeys.all(tenantId), "llm-usage"] as const,
  overview: (tenantId: string, filters: LlmUsageFilters) =>
    [...llmUsageKeys.all(tenantId), "overview", filters] as const,
  report: (tenantId: string, filters: LlmUsageFilters, groupBy: LlmUsageGroupBy, cursor?: string) =>
    [...llmUsageKeys.all(tenantId), "report", groupBy, filters, cursor] as const,
  requests: (tenantId: string, filters: LlmRequestFilters, cursor?: string) =>
    [...llmUsageKeys.all(tenantId), "requests", filters, cursor] as const,
  requestAttempts: (tenantId: string, requestId: string) =>
    [...llmUsageKeys.all(tenantId), "request-attempts", requestId] as const,
  requestPayload: (tenantId: string, requestId: string) =>
    [...llmUsageKeys.all(tenantId), "request-payload", requestId] as const,
  backendCosts: (tenantId: string, filters: BackendCostFilters, cursor?: string) =>
    [...llmUsageKeys.all(tenantId), "backend-costs", filters, cursor] as const,
  myOverview: (userId: string, tenant: string, filters: LlmUsageFilters) =>
    [...meKeys.all, userId, "llm-usage", tenant, "overview", filters] as const,
  myRequests: (userId: string, tenant: string, filters: LlmRequestFilters, cursor?: string) =>
    [...meKeys.all, userId, "llm-usage", tenant, "requests", filters, cursor] as const,
};

export type BackendCostFilters = { from: string; to: string; provider_id?: string };

export const llmBackendCostsQuery = (
  tenantId: string,
  filters: BackendCostFilters,
  cursor?: string,
) =>
  queryOptions({
    queryKey: llmUsageKeys.backendCosts(tenantId, filters, cursor),
    placeholderData: keepPreviousPage(tenantKeys.all(tenantId)),
    queryFn: ({ signal }) =>
      api.llmUsage.listBackendCosts({
        query: { ...filters, page_size: USAGE_PAGE_SIZE, page_token: cursor },
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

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
  cursor?: string,
) => {
  const { granularity: _g, ...reportFilters } = filters;
  return queryOptions({
    queryKey: llmUsageKeys.report(tenantId, reportFilters, groupBy, cursor),
    placeholderData: keepPreviousPage(tenantKeys.all(tenantId)),
    queryFn: ({ signal }) =>
      api.llmUsage.getReport({
        query: {
          ...reportFilters,
          group_by: groupBy,
          page_size: USAGE_PAGE_SIZE,
          page_token: cursor,
        },
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });
};

export const myLlmUsageOverviewQuery = (userId: string, tenant: string, filters: LlmUsageFilters) =>
  queryOptions({
    queryKey: llmUsageKeys.myOverview(userId, tenant, filters),
    queryFn: ({ signal }) =>
      api.llmUsage.getMy({
        query: filters,
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
  });

export const myLlmUsageRequestsQuery = (
  userId: string,
  tenant: string,
  filters: LlmRequestFilters,
  cursor?: string,
) =>
  queryOptions({
    queryKey: llmUsageKeys.myRequests(userId, tenant, filters, cursor),
    placeholderData: keepPreviousPage([...meKeys.all, userId, "llm-usage", tenant]),
    queryFn: ({ signal }) =>
      api.llmUsage.listMyRequests({
        query: { ...filters, page_size: USAGE_PAGE_SIZE, page_token: cursor },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const llmUsageRequestsQuery = (
  tenantId: string,
  filters: LlmRequestFilters,
  cursor?: string,
) =>
  queryOptions({
    queryKey: llmUsageKeys.requests(tenantId, filters, cursor),
    placeholderData: keepPreviousPage(tenantKeys.all(tenantId)),
    queryFn: ({ signal }) =>
      api.llmUsage.listRequests({
        query: { ...filters, page_size: USAGE_PAGE_SIZE, page_token: cursor },
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const llmRequestAttemptsQuery = (tenantId: string, requestId: string) =>
  queryOptions({
    queryKey: llmUsageKeys.requestAttempts(tenantId, requestId),
    queryFn: ({ signal }) =>
      api.llmUsage.listRequestAttempts({
        path: { request_id: requestId },
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    refetchOnWindowFocus: false,
    retry: false,
  });

export const llmRequestPayloadQuery = (tenantId: string, requestId: string) =>
  queryOptions({
    queryKey: llmUsageKeys.requestPayload(tenantId, requestId),
    queryFn: ({ signal }) =>
      api.llmUsage.getRequestPayload({
        path: { request_id: requestId },
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
    gcTime: 0,
    refetchOnWindowFocus: false,
    retry: false,
  });

export async function exportLlmUsageReport(
  tenantId: string,
  filters: LlmUsageFilters,
  groupBy: LlmUsageGroupBy,
): Promise<void> {
  const { granularity: _g, ...reportFilters } = filters;
  const { data, error, response } = await api.raw.GET("/usage/llm/report/export", {
    params: {
      query: { ...reportFilters, group_by: groupBy },
      header: { "X-OpenGent-Tenant": tenantId },
    },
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
