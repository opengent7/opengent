// @vitest-environment jsdom
import type { components } from "@opengent/sdk";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { auditQuery, getAuditPageSince } from "~/features/audit/api";
import {
  collectAuditLogsForExport,
  escapeCsvCell,
  formatAuditCsv,
  formatAuditCsvPartsAsync,
  formatAuditJson,
  formatAuditJsonPartsAsync,
} from "~/features/audit/exportAudit";

type Entry = components["schemas"]["AuditLog"];

const SAMPLE: Entry = {
  id: "aud_1",
  tenant_id: "tnt_acme",
  created_at: "2026-10-10T08:00:00Z",
  actor_type: "user",
  actor_id: "usr_1",
  actor_role: "tenant_admin",
  action: "deleteTarget",
  resource_type: "target",
  resource_id: "tgt_main",
  result: "failure",
  ip: "203.0.113.8",
  user_agent: 'curl/8 "quoted"',
  params: { reason: "=SUM(A1:A2)" },
};

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("exportAudit", () => {
  it("neutralizes spreadsheet formulas and escapes quotes/commas in CSV", () => {
    expect(escapeCsvCell("=cmd|' /C calc'!A0")).toBe("'=cmd|' /C calc'!A0");
    expect(escapeCsvCell("+123")).toBe("'+123");
    expect(escapeCsvCell('a,"b"\nc')).toBe('"a,""b""\nc"');
  });

  it("formats tenant and platform CSV with UTF-8 BOM", async () => {
    const tenantCsv = formatAuditCsv([SAMPLE], { includeTenant: false });
    expect(tenantCsv.startsWith("\uFEFFid,created_at,")).toBe(true);
    expect(tenantCsv).toContain('"curl/8 ""quoted"""');

    const platformCsv = formatAuditCsv([SAMPLE], { includeTenant: true });
    expect(platformCsv.startsWith("\uFEFFtenant_id,id,created_at,")).toBe(true);
    expect(platformCsv).toContain("tnt_acme,aud_1,");

    const rows = Array.from({ length: 250 }, (_, i) => ({ ...SAMPLE, id: `aud_${i}` }));
    const syncCsv = formatAuditCsv(rows, { includeTenant: false });
    const asyncParts = await formatAuditCsvPartsAsync(rows, { includeTenant: false });
    expect(asyncParts.join("")).toBe(syncCsv);
  });

  it("formats JSON pretty for <=200 rows and compact for >200 rows while respecting AbortSignal", async () => {
    const small = [SAMPLE, { ...SAMPLE, id: "aud_2" }];
    const smallParts = await formatAuditJsonPartsAsync(small);
    expect(smallParts.join("")).toBe(formatAuditJson(small));
    expect(JSON.parse(smallParts.join(""))).toEqual(small);

    const large = Array.from({ length: 250 }, (_, i) => ({ ...SAMPLE, id: `aud_${i}` }));
    const largeParts = await formatAuditJsonPartsAsync(large);
    const largeText = largeParts.join("");
    expect(largeText).toBe(`${JSON.stringify(large)}\n`);
    expect(JSON.parse(largeText)).toEqual(large);

    const ac = new AbortController();
    ac.abort();
    await expect(
      formatAuditCsvPartsAsync(large, { includeTenant: false }, ac.signal),
    ).rejects.toMatchObject({ name: "AbortError" });
    await expect(formatAuditJsonPartsAsync(large, ac.signal)).rejects.toMatchObject({
      name: "AbortError",
    });
  });

  it("reuses current single-page data without extra API requests", async () => {
    const listSpy = vi.spyOn(api.auditLogs, "list");
    const res = await collectAuditLogsForExport(
      "acme",
      { range: "7d" },
      { items: [SAMPLE], next_page_token: undefined },
    );
    expect(res).toEqual({ items: [SAMPLE], truncated: false });
    expect(listSpy).not.toHaveBeenCalled();
  });

  it("seeds from currentPage when !search.cursor and reuses the exact page-1 since timestamp after clock advance", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-10-10T10:00:00.000Z"));
    const expectedSince = "2026-10-03T10:00:00.000Z";
    const listSpy = vi
      .spyOn(api.auditLogs, "list")
      .mockResolvedValueOnce({ items: [SAMPLE], next_page_token: "p2" })
      .mockResolvedValueOnce({ items: [{ ...SAMPLE, id: "aud_2" }], next_page_token: undefined });

    const page1 = await auditQuery("acme", { range: "7d", result: "failure" }).queryFn!({
      signal: new AbortController().signal,
    } as never);
    expect(getAuditPageSince(page1)).toBe(expectedSince);

    vi.advanceTimersByTime(10 * 60 * 1000);

    const res = await collectAuditLogsForExport("acme", { range: "7d", result: "failure" }, page1);
    expect(res.items.map((x) => x.id)).toEqual(["aud_1", "aud_2"]);
    expect(res.truncated).toBe(false);
    expect(listSpy).toHaveBeenCalledTimes(2);
    expect(listSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({
        headers: { "X-OpenGent-Tenant": "acme" },
        query: expect.objectContaining({
          page_size: 200,
          page_token: "p2",
          since: expectedSince,
          result: "failure",
        }),
      }),
    );
  });

  it("restarts from page 1 with one frozen since when a relative-range currentPage lacks its original since", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-10-10T10:10:00.000Z"));
    const expectedSince = "2026-10-03T10:10:00.000Z";
    const listSpy = vi
      .spyOn(api.auditLogs, "list")
      .mockResolvedValueOnce({ items: [SAMPLE], next_page_token: "p2" })
      .mockResolvedValueOnce({ items: [{ ...SAMPLE, id: "aud_2" }], next_page_token: undefined });

    const res = await collectAuditLogsForExport(
      "acme",
      { range: "7d", result: "failure" },
      { items: [SAMPLE], next_page_token: "p2" },
    );
    expect(res.items.map((x) => x.id)).toEqual(["aud_1", "aud_2"]);
    expect(listSpy).toHaveBeenCalledTimes(2);
    expect(listSpy.mock.calls[0]?.[0]?.query).toMatchObject({
      page_size: 200,
      page_token: undefined,
      since: expectedSince,
    });
    expect(listSpy.mock.calls[1]?.[0]?.query).toMatchObject({
      page_size: 200,
      page_token: "p2",
      since: expectedSince,
    });
  });

  it("starts from page 1 when search.cursor is set instead of reusing a deep page", async () => {
    const listSpy = vi
      .spyOn(api.auditLogs, "list")
      .mockResolvedValueOnce({ items: [SAMPLE], next_page_token: "p2" })
      .mockResolvedValueOnce({ items: [{ ...SAMPLE, id: "aud_2" }], next_page_token: undefined });

    const res = await collectAuditLogsForExport(
      "acme",
      { range: "7d", cursor: "p2" },
      { items: [{ ...SAMPLE, id: "aud_2" }], next_page_token: undefined },
    );
    expect(res.items.map((x) => x.id)).toEqual(["aud_1", "aud_2"]);
    expect(listSpy).toHaveBeenCalledTimes(2);
    expect(listSpy.mock.calls[0]?.[0]?.query?.page_token).toBeUndefined();
  });

  it("aborts multi-page export when signal aborts between pages", async () => {
    const controller = new AbortController();
    const listSpy = vi.spyOn(api.auditLogs, "list").mockImplementationOnce(async () => {
      controller.abort();
      return { items: [{ ...SAMPLE, id: "aud_2" }], next_page_token: "p3" };
    });

    await expect(
      collectAuditLogsForExport(
        "acme",
        { range: "7d" },
        { items: [SAMPLE], next_page_token: "p2", since: "2026-10-03T08:00:00.000Z" },
        controller.signal,
      ),
    ).rejects.toMatchObject({ name: "AbortError" });
    expect(listSpy).toHaveBeenCalledTimes(1);
    expect(listSpy.mock.calls[0]?.[0]?.headers).toEqual({ "X-OpenGent-Tenant": "acme" });
  });
});
