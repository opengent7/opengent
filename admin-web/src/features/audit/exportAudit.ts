import type { components } from "@opengent/sdk";

import { api } from "~/api/client";
import { type AuditSearch, getAuditPageSince } from "~/features/audit/api";
import { sinceOf } from "~/features/audit/range";

type Entry = components["schemas"]["AuditLog"];

export type ReusableAuditPage = {
  items: Entry[];
  next_page_token?: string;
  since?: string;
};

export const MAX_AUDIT_EXPORT_ROWS = 1000;
const EXPORT_PAGE_SIZE = 200;
const FORMAT_CHUNK_SIZE = 100;
const PRETTY_JSON_ROW_LIMIT = 200;

const TENANT_CSV_HEADER =
  "\uFEFFid,created_at,actor_type,actor_id,actor_role,action,resource_type,resource_id,result,ip,user_agent,params";
const PLATFORM_CSV_HEADER =
  "\uFEFFtenant_id,id,created_at,actor_type,actor_id,actor_role,action,resource_type,resource_id,result,ip,user_agent,params";
const CSV_FORMULA_PREFIX = /^[=+\-@\t\r]/;
const CSV_SPECIAL_CHARS = /[",\r\n]/;

export function escapeCsvCell(raw: unknown): string {
  if (raw === null || raw === undefined || raw === "") return "";
  const str = typeof raw === "string" ? raw : String(raw);
  if (str.length === 0) return "";
  const safe = CSV_FORMULA_PREFIX.test(str) ? `'${str}` : str;
  if (CSV_SPECIAL_CHARS.test(safe)) {
    return `"${safe.replaceAll('"', '""')}"`;
  }
  return safe;
}

function formatAuditCsvRow(item: Entry, includeTenant: boolean): string {
  const base = `${escapeCsvCell(item.id)},${escapeCsvCell(item.created_at)},${escapeCsvCell(item.actor_type)},${escapeCsvCell(item.actor_id)},${escapeCsvCell(item.actor_role ?? "")},${escapeCsvCell(item.action)},${escapeCsvCell(item.resource_type)},${escapeCsvCell(item.resource_id)},${escapeCsvCell(item.result)},${escapeCsvCell(item.ip ?? "")},${escapeCsvCell(item.user_agent ?? "")},${escapeCsvCell(item.params ? JSON.stringify(item.params) : "")}`;
  return includeTenant ? `${escapeCsvCell(item.tenant_id ?? "")},${base}` : base;
}

function yieldToMacrotask(): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function abortExportError(): DOMException {
  return new DOMException("Audit export aborted", "AbortError");
}

function isExportAborted(signal?: AbortSignal, shouldCancel?: () => boolean): boolean {
  return Boolean(signal?.aborted || shouldCancel?.());
}

export function formatAuditCsv(items: Entry[], options: { includeTenant: boolean }): string {
  const header = options.includeTenant ? PLATFORM_CSV_HEADER : TENANT_CSV_HEADER;
  const lines = new Array<string>(items.length + 1);
  lines[0] = header;
  for (let i = 0; i < items.length; i++) {
    lines[i + 1] = formatAuditCsvRow(items[i]!, options.includeTenant);
  }
  return `${lines.join("\r\n")}\r\n`;
}

export async function formatAuditCsvPartsAsync(
  items: readonly Entry[],
  options: { includeTenant: boolean },
  signal?: AbortSignal,
  shouldCancel?: () => boolean,
): Promise<BlobPart[]> {
  if (isExportAborted(signal, shouldCancel)) throw abortExportError();
  const header = options.includeTenant ? PLATFORM_CSV_HEADER : TENANT_CSV_HEADER;
  const parts: BlobPart[] = [`${header}\r\n`];
  for (let i = 0; i < items.length; i += FORMAT_CHUNK_SIZE) {
    if (i > 0) {
      await yieldToMacrotask();
      if (isExportAborted(signal, shouldCancel)) throw abortExportError();
    }
    const end = Math.min(i + FORMAT_CHUNK_SIZE, items.length);
    const chunkLines = new Array<string>(end - i);
    for (let j = i; j < end; j++) {
      chunkLines[j - i] = formatAuditCsvRow(items[j]!, options.includeTenant);
    }
    parts.push(`${chunkLines.join("\r\n")}\r\n`);
  }
  return parts;
}

export function formatAuditJson(items: Entry[]): string {
  if (items.length > PRETTY_JSON_ROW_LIMIT) {
    return `${JSON.stringify(items)}\n`;
  }
  return `${JSON.stringify(items, null, 2)}\n`;
}

export async function formatAuditJsonPartsAsync(
  items: readonly Entry[],
  signal?: AbortSignal,
  shouldCancel?: () => boolean,
): Promise<BlobPart[]> {
  if (isExportAborted(signal, shouldCancel)) throw abortExportError();
  if (items.length === 0) {
    return ["[]\n"];
  }
  const pretty = items.length <= PRETTY_JSON_ROW_LIMIT;
  const parts: BlobPart[] = [pretty ? "[\n" : "["];
  for (let i = 0; i < items.length; i += FORMAT_CHUNK_SIZE) {
    if (i > 0) {
      await yieldToMacrotask();
      if (isExportAborted(signal, shouldCancel)) throw abortExportError();
    }
    const end = Math.min(i + FORMAT_CHUNK_SIZE, items.length);
    const chunk = new Array<string>(end - i);
    for (let j = i; j < end; j++) {
      if (pretty) {
        const serialized = JSON.stringify(items[j], null, 2).replaceAll("\n", "\n  ");
        chunk[j - i] = j > 0 ? `,\n  ${serialized}` : `  ${serialized}`;
      } else {
        const serialized = JSON.stringify(items[j]);
        chunk[j - i] = j > 0 ? `,${serialized}` : serialized;
      }
    }
    parts.push(chunk.join(""));
  }
  parts.push(pretty ? "\n]\n" : "]\n");
  return parts;
}

export function auditExportFilename(tenant: string | undefined, format: "csv" | "json"): string {
  const scope = (tenant ?? "platform").replace(/[^a-zA-Z0-9_-]/g, "_");
  const stamp = new Date().toISOString().slice(0, 10);
  return `audit-${scope}-${stamp}.${format}`;
}

export async function collectAuditLogsForExport(
  tenant: string | undefined,
  search: AuditSearch,
  currentPage?: ReusableAuditPage,
  signal?: AbortSignal,
  shouldCancel?: () => boolean,
): Promise<{ items: Entry[]; truncated: boolean }> {
  if (isExportAborted(signal, shouldCancel)) {
    throw abortExportError();
  }
  if (currentPage && !search.cursor && !currentPage.next_page_token) {
    if (currentPage.items.length > MAX_AUDIT_EXPORT_ROWS) {
      return {
        items: currentPage.items.slice(0, MAX_AUDIT_EXPORT_ROWS),
        truncated: true,
      };
    }
    return { items: currentPage.items, truncated: false };
  }
  const pageSince = currentPage?.since ?? getAuditPageSince(currentPage);
  const canReuseFirstPage =
    Boolean(currentPage) &&
    !search.cursor &&
    (currentPage?.items.length ?? 0) > 0 &&
    (search.range === "all" || pageSince !== undefined);
  const since =
    search.range === "all"
      ? undefined
      : canReuseFirstPage && pageSince !== undefined
        ? pageSince
        : sinceOf(search.range);
  const collected: Entry[] = [];
  let token: string | undefined;
  let truncated = false;

  if (canReuseFirstPage && currentPage) {
    if (currentPage.items.length >= MAX_AUDIT_EXPORT_ROWS) {
      return {
        items: currentPage.items.slice(0, MAX_AUDIT_EXPORT_ROWS),
        truncated:
          Boolean(currentPage.next_page_token) || currentPage.items.length > MAX_AUDIT_EXPORT_ROWS,
      };
    }
    collected.push(...currentPage.items);
    token = currentPage.next_page_token;
  }

  while (collected.length < MAX_AUDIT_EXPORT_ROWS) {
    if (isExportAborted(signal, shouldCancel)) {
      throw abortExportError();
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
    if (isExportAborted(signal, shouldCancel)) {
      throw abortExportError();
    }
    if (res.items.length > remaining) {
      collected.push(...res.items.slice(0, remaining));
      truncated = true;
      break;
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
