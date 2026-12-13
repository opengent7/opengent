import type { components } from "@opengent/sdk";

import { api } from "~/api/client";
import type { AuditSearch } from "~/features/audit/api";
import { sinceOf } from "~/features/audit/range";

type Entry = components["schemas"]["AuditLog"];

export const MAX_AUDIT_EXPORT_ROWS = 1000;
const EXPORT_PAGE_SIZE = 100;

/**
 * 遵循 RFC-4180 并抵御电子表格公式注入（以 `=`, `+`, `-`, `@`, `\t`, `\r` 开头时前置单引号）。
 */
export function escapeCsvCell(raw: unknown): string {
  const str = raw === null || raw === undefined ? "" : String(raw);
  const safe = /^[=+\-@\t\r]/.test(str) ? `'${str}` : str;
  if (/[",\r\n]/.test(safe)) {
    return `"${safe.replaceAll('"', '""')}"`;
  }
  return safe;
}

export function formatAuditCsv(items: Entry[], options: { includeTenant: boolean }): string {
  const columns = [
    ...(options.includeTenant ? ["tenant_id"] : []),
    "id",
    "created_at",
    "actor_type",
    "actor_id",
    "actor_role",
    "action",
    "resource_type",
    "resource_id",
    "result",
    "ip",
    "user_agent",
    "params",
  ] as const;

  const lines = [columns.join(",")];
  for (const item of items) {
    const row: Record<(typeof columns)[number], unknown> = {
      tenant_id: item.tenant_id ?? "",
      id: item.id,
      created_at: item.created_at,
      actor_type: item.actor_type,
      actor_id: item.actor_id,
      actor_role: item.actor_role ?? "",
      action: item.action,
      resource_type: item.resource_type,
      resource_id: item.resource_id,
      result: item.result,
      ip: item.ip ?? "",
      user_agent: item.user_agent ?? "",
      params: item.params ? JSON.stringify(item.params) : "",
    };
    lines.push(columns.map((col) => escapeCsvCell(row[col])).join(","));
  }
  return `\uFEFF${lines.join("\r\n")}\r\n`;
}

export function formatAuditJson(items: Entry[]): string {
  return `${JSON.stringify(items, null, 2)}\n`;
}

export function auditExportFilename(tenant: string | undefined, format: "csv" | "json"): string {
  const scope = (tenant ?? "platform").replace(/[^a-zA-Z0-9_-]/g, "_");
  const stamp = new Date().toISOString().slice(0, 10);
  return `audit-${scope}-${stamp}.${format}`;
}

export async function collectAuditLogsForExport(
  tenant: string | undefined,
  search: AuditSearch,
  currentPage?: { items: Entry[]; next_page_token?: string },
  signal?: AbortSignal,
): Promise<{ items: Entry[]; truncated: boolean }> {
  if (signal?.aborted) {
    throw new DOMException("Audit export aborted", "AbortError");
  }
  if (currentPage && !search.cursor && !currentPage.next_page_token) {
    return { items: currentPage.items, truncated: false };
  }
  const since = sinceOf(search.range);
  const collected: Entry[] = [];
  let token: string | undefined;
  let truncated = false;

  while (collected.length < MAX_AUDIT_EXPORT_ROWS) {
    if (signal?.aborted) {
      throw new DOMException("Audit export aborted", "AbortError");
    }
    const remaining = MAX_AUDIT_EXPORT_ROWS - collected.length;
    const filter = {
      page_size: Math.min(EXPORT_PAGE_SIZE, remaining),
      page_token: token,
      since,
      actor_id: search.actor,
      action: search.action || undefined,
      resource_type: search.resource_type || undefined,
      result: search.result,
    };
    // 显式固定导出起始租户头，防止翻页期间切换租户导致跨租户审计数据混入同一导出文件。
    const res = tenant
      ? await api.auditLogs.list({
          query: filter,
          headers: { "X-OpenGent-Tenant": tenant },
          signal,
        })
      : await api.auditLogs.listPlatform({
          query: { ...filter, tenant_id: search.tenant },
          signal,
        });
    if (signal?.aborted) {
      throw new DOMException("Audit export aborted", "AbortError");
    }
    collected.push(...res.items);
    if (!res.next_page_token || res.items.length === 0) {
      break;
    }
    if (collected.length >= MAX_AUDIT_EXPORT_ROWS) {
      truncated = true;
      break;
    }
    token = res.next_page_token;
  }

  return { items: collected, truncated };
}
