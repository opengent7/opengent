// @vitest-environment jsdom
import type { components } from "@opengent/sdk";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  collectAuditLogsForExport,
  escapeCsvCell,
  formatAuditCsv,
  formatAuditJson,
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

afterEach(() => vi.restoreAllMocks());

describe("exportAudit", () => {
  it("neutralizes spreadsheet formulas and escapes quotes/commas in CSV", () => {
    expect(escapeCsvCell("=cmd|' /C calc'!A0")).toBe("'=cmd|' /C calc'!A0");
    expect(escapeCsvCell("+123")).toBe("'+123");
    expect(escapeCsvCell('a,"b"\nc')).toBe('"a,""b""\nc"');
  });

  it("formats tenant and platform CSV with UTF-8 BOM", () => {
    const tenantCsv = formatAuditCsv([SAMPLE], { includeTenant: false });
    expect(tenantCsv.startsWith("\uFEFFid,created_at,")).toBe(true);
    expect(tenantCsv).toContain('"curl/8 ""quoted"""');

    const platformCsv = formatAuditCsv([SAMPLE], { includeTenant: true });
    expect(platformCsv.startsWith("\uFEFFtenant_id,id,created_at,")).toBe(true);
    expect(platformCsv).toContain("tnt_acme,aud_1,");
  });

  it("formats pretty JSON array", () => {
    const json = formatAuditJson([SAMPLE]);
    expect(JSON.parse(json)).toEqual([SAMPLE]);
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

  it("paginates multi-page audit logs when exporting", async () => {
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
    expect(res.truncated).toBe(false);
    expect(listSpy).toHaveBeenCalledTimes(2);
    for (const call of listSpy.mock.calls) {
      expect(call[0]?.headers).toEqual({ "X-OpenGent-Tenant": "acme" });
    }
  });

  it("aborts multi-page export when signal aborts between pages", async () => {
    const controller = new AbortController();
    const listSpy = vi.spyOn(api.auditLogs, "list").mockImplementationOnce(async () => {
      controller.abort();
      return { items: [SAMPLE], next_page_token: "p2" };
    });

    await expect(
      collectAuditLogsForExport(
        "acme",
        { range: "7d" },
        { items: [SAMPLE], next_page_token: "p2" },
        controller.signal,
      ),
    ).rejects.toMatchObject({ name: "AbortError" });
    expect(listSpy).toHaveBeenCalledTimes(1);
    expect(listSpy.mock.calls[0]?.[0]?.headers).toEqual({ "X-OpenGent-Tenant": "acme" });
  });
});
