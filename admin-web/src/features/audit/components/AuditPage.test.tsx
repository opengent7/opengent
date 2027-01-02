import { fillInput } from "~/test/render";
import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  isRedirect,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";
import { z } from "zod";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { auditKeys, auditQuery, dashboardAuditQuery } from "~/features/audit/api";
import { AuditPage, formatJsonPreview } from "~/features/audit/components/AuditPage";
import * as exportAuditMod from "~/features/audit/exportAudit";
import { RANGES } from "~/features/audit/range";
import { advanceSessionEpoch } from "~/features/auth/session";
import * as downloadMod from "~/features/usage/download";
import { i18n } from "~/i18n";
import { Route as AuditRoute } from "~/routes/_app/t/$tenantSlug/audit";
import { Route as CapabilitiesRoute } from "~/routes/_app/t/$tenantSlug/capabilities";

type ProxyReq = components["schemas"]["McpProxyRequest"];

const accessRef = vi.hoisted(() => ({ current: null as TenantAccess | null }));
vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useCurrentAccess: () => accessRef.current,
}));

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  vi.restoreAllMocks();
  accessRef.current = null;
});

const pureAuditorAccess: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "auditor",
  viaPlatform: false,
  managedProjectIds: [],
};

function renderTenantAuditRoute(initialEntry = "/t/acme/audit") {
  const rootRoute = createRootRoute({ component: Outlet });
  const auditRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/audit",
    validateSearch: z.object({
      tab: z.enum(["logs", "mcp_proxy"]).optional().catch(undefined),
      range: z.enum(RANGES).catch("7d").default("7d"),
      actor: z.string().optional(),
      action: z.string().optional(),
      resource_type: z.string().optional(),
      result: z.enum(["success", "failure"]).optional().catch(undefined),
      cursor: z.string().optional(),
      mcp_status: z
        .enum(["ok", "denied", "upstream_error", "failed", "aborted"])
        .optional()
        .catch(undefined),
      mcp_server_id: z.string().optional(),
      mcp_cursor: z.string().optional(),
    }),
    component: function TestAuditRoute() {
      const navigate = auditRoute.useNavigate();
      const params = auditRoute.useParams() as { tenantSlug: string };
      return (
        <AuditPage
          tenant={params.tenantSlug}
          search={auditRoute.useSearch()}
          onSearch={(search) => void navigate({ search, replace: true })}
        />
      );
    },
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([auditRoute]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  });
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}

describe("Tenant AuditPage MCP proxy audit tab", () => {
  it("allows pure tenant auditor through /audit route guard (not /capabilities) and syncs filters and cursor to URL", async () => {
    const user = userEvent.setup();
    accessRef.current = pureAuditorAccess;

    const capsGuard = CapabilitiesRoute.options.beforeLoad as (args: {
      context: { access: TenantAccess };
    }) => void;
    let capsThrew: unknown;
    try {
      capsGuard({ context: { access: pureAuditorAccess } });
    } catch (e) {
      capsThrew = e;
    }
    expect(isRedirect(capsThrew)).toBe(true);

    const auditGuard = AuditRoute.options.beforeLoad as (args: {
      context: { access: TenantAccess };
    }) => void;
    expect(() => auditGuard({ context: { access: pureAuditorAccess } })).not.toThrow();

    vi.spyOn(api.auditLogs, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    const row1: ProxyReq = {
      id: "mrq_1",
      project_id: "prj_1",
      user_id: "usr_1",
      instance_id: "ins_alpha",
      mcp_server_id: "mcp_linear",
      mcp_server_name: "linear",
      transport: "streamable_http",
      method: "POST",
      status: "ok",
      status_code: 200,
      latency_ms: 42,
      bytes_in: 64,
      bytes_out: 256,
      occurred_at: "2026-12-06T01:00:00Z",
    };
    const row2: ProxyReq = {
      ...row1,
      id: "mrq_2",
      instance_id: "ins_beta",
      status: "denied",
      error_class: "denied",
      status_code: 403,
      latency_ms: 4,
    };
    const listSpy = vi
      .spyOn(api.mcpServers, "listMcpProxyRequests")
      .mockRejectedValueOnce(new Error("transient"))
      .mockResolvedValueOnce({ items: [row1], next_page_token: "tok_next" })
      .mockResolvedValueOnce({ items: [row2] });

    const router = renderTenantAuditRoute("/t/acme/audit");
    await screen.findByRole("tab", { name: /MCP 代理审计|MCP proxy audit/ });
    await user.click(screen.getByRole("tab", { name: /MCP 代理审计|MCP proxy audit/ }));

    await waitFor(() => expect(router.state.location.searchStr).toContain("tab=mcp_proxy"));
    await user.click(await screen.findByRole("button", { name: /重试|Retry/ }));
    await screen.findByText("ins_alpha");
    expect(screen.getByText("linear")).toBeInTheDocument();
    expect(screen.getByText("42 ms")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /下一页|Next/ }));
    await screen.findByText("ins_beta");
    await waitFor(() => expect(router.state.location.searchStr).toContain("mcp_cursor=tok_next"));
    expect(listSpy).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      query: {
        status: undefined,
        mcp_server_id: undefined,
        page_token: "tok_next",
        page_size: 50,
      },
      signal: expect.any(AbortSignal),
    });
  });

  it("restores MCP proxy filters and cursor directly from shared URL search params", async () => {
    accessRef.current = pureAuditorAccess;
    vi.spyOn(api.auditLogs, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    const listSpy = vi.spyOn(api.mcpServers, "listMcpProxyRequests").mockResolvedValue({
      items: [
        {
          id: "mrq_deep",
          project_id: "prj_1",
          user_id: "usr_1",
          instance_id: "ins_deep",
          mcp_server_id: "mcp_linear",
          mcp_server_name: "linear",
          transport: "sse",
          method: "GET",
          status: "denied",
          error_class: "denied",
          status_code: 403,
          latency_ms: 8,
          bytes_in: 0,
          bytes_out: 0,
          occurred_at: "2026-12-06T01:00:00Z",
        },
      ],
    });

    renderTenantAuditRoute(
      "/t/acme/audit?tab=mcp_proxy&mcp_status=denied&mcp_server_id=mcp_linear&mcp_cursor=tok_page2",
    );
    await screen.findByText("ins_deep");
    expect(listSpy).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      query: {
        status: "denied",
        mcp_server_id: "mcp_linear",
        page_token: "tok_page2",
        page_size: 50,
      },
      signal: expect.any(AbortSignal),
    });
  });

  it("keeps Previous button visible on an empty deep-linked cursor page and returns to page 1", async () => {
    const user = userEvent.setup();
    accessRef.current = pureAuditorAccess;
    vi.spyOn(api.auditLogs, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    const listSpy = vi
      .spyOn(api.mcpServers, "listMcpProxyRequests")
      .mockResolvedValueOnce({ items: [] })
      .mockResolvedValueOnce({
        items: [
          {
            id: "mrq_first",
            project_id: "prj_1",
            user_id: "usr_1",
            instance_id: "ins_first_page",
            mcp_server_id: "mcp_linear",
            mcp_server_name: "linear",
            transport: "streamable_http",
            method: "POST",
            status: "ok",
            status_code: 200,
            latency_ms: 15,
            bytes_in: 32,
            bytes_out: 64,
            occurred_at: "2026-12-06T01:00:00Z",
          },
        ],
      });

    const router = renderTenantAuditRoute("/t/acme/audit?tab=mcp_proxy&mcp_cursor=tok_pruned");
    await screen.findByText(/还没有经平台网关代理的请求|No proxy requests/);
    const prevBtn = screen.getByRole("button", { name: /上一页|Previous/ });
    expect(prevBtn).toBeEnabled();
    await user.click(prevBtn);
    await screen.findByText("ins_first_page");
    await waitFor(() => expect(router.state.location.searchStr).not.toContain("mcp_cursor="));
    expect(listSpy).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      query: {
        status: undefined,
        mcp_server_id: undefined,
        page_token: undefined,
        page_size: 50,
      },
      signal: expect.any(AbortSignal),
    });
  });

  it("does not query hidden regular audit logs when opening MCP proxy tab directly and typing filters", async () => {
    const user = userEvent.setup();
    accessRef.current = pureAuditorAccess;
    const auditListSpy = vi.spyOn(api.auditLogs, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    const mcpListSpy = vi.spyOn(api.mcpServers, "listMcpProxyRequests").mockResolvedValue({
      items: [],
    });

    const router = renderTenantAuditRoute("/t/acme/audit?tab=mcp_proxy");
    const serverFilter = await screen.findByLabelText(/MCP Server/);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"], shouldAdvanceTime: true });
    try {
      await fillInput(user, serverFilter, "abc");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(300);
      });
    } finally {
      vi.useRealTimers();
    }

    await waitFor(() => {
      expect(router.state.location.searchStr).toContain("mcp_server_id=abc");
      expect(mcpListSpy).toHaveBeenLastCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        query: expect.objectContaining({ mcp_server_id: "abc" }),
        signal: expect.any(AbortSignal),
      });
    });
    expect(auditListSpy).toHaveBeenCalledTimes(0);

    await user.click(screen.getByRole("tab", { name: /操作日志|Operation logs/ }));
    await waitFor(() => expect(auditListSpy).toHaveBeenCalledTimes(1));
  });

  it("keeps auditQuery queryKey stable across minute boundaries while computing fresh since in queryFn", async () => {
    vi.useFakeTimers();
    try {
      vi.setSystemTime(new Date("2026-12-25T10:00:10Z"));
      const q1 = auditQuery("acme", { range: "7d" });

      vi.setSystemTime(new Date("2026-12-25T10:05:45Z"));
      const q2 = auditQuery("acme", { range: "7d" });

      expect(q1.queryKey).toEqual(q2.queryKey);
      expect(q1.queryKey).toEqual(auditKeys.list("acme", { range: "7d" }));
      expect(JSON.stringify(q1.queryKey)).not.toContain("2026-12-");

      const listSpy = vi.spyOn(api.auditLogs, "list").mockResolvedValue({ items: [] });
      await q2.queryFn!({} as never);
      expect(listSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        query: expect.objectContaining({ since: "2026-12-18T10:05:45.000Z" }),
      });
    } finally {
      vi.useRealTimers();
    }
  });

  it("requests page_size 6 in dashboardAuditQuery with an isolated cache key under the shared audit invalidation prefix", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const listSpy = vi.spyOn(api.auditLogs, "list").mockResolvedValue({ items: [] });

    const dashQ = dashboardAuditQuery("acme", 6);
    const fullQ = auditQuery("acme", { range: "7d" });

    expect(dashQ.queryKey).toEqual(auditKeys.recent("acme", 6));
    expect(dashQ.queryKey).not.toEqual(fullQ.queryKey);
    expect(dashQ.queryKey.slice(0, auditKeys.all("acme").length)).toEqual(auditKeys.all("acme"));
    expect(fullQ.queryKey.slice(0, auditKeys.all("acme").length)).toEqual(auditKeys.all("acme"));

    await dashQ.queryFn!({} as never);
    expect(listSpy).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      query: { page_size: 6, since: expect.any(String) },
    });

    const makeAuditLog = (id: string): components["schemas"]["AuditLog"] => ({
      id,
      actor_type: "user",
      actor_id: "usr_1",
      actor_role: "tenant_admin",
      ip: "127.0.0.1",
      user_agent: "vitest",
      action: "createInstance",
      resource_type: "instance",
      resource_id: "ins_1",
      params: {},
      result: "success",
      created_at: "2026-12-25T10:00:00Z",
    });
    const dashEntry = { items: Array.from({ length: 6 }, (_, i) => makeAuditLog(`dash_${i}`)) };
    const fullEntry = { items: Array.from({ length: 50 }, (_, i) => makeAuditLog(`full_${i}`)) };
    qc.setQueryData(dashQ.queryKey, dashEntry);
    qc.setQueryData(fullQ.queryKey, fullEntry);

    expect(qc.getQueryData(dashQ.queryKey)).toBe(dashEntry);
    expect(qc.getQueryData(fullQ.queryKey)).toBe(fullEntry);

    await qc.invalidateQueries({ queryKey: auditKeys.all("acme") });
    expect(qc.getQueryState(dashQ.queryKey)?.isInvalidated).toBe(true);
    expect(qc.getQueryState(fullQ.queryKey)?.isInvalidated).toBe(true);
    qc.clear();
  });
});

describe("AuditDetailSheet bounded params preview", () => {
  it("matches JSON.stringify(value, null, 2) exactly across edge-case values and truncation boundaries", () => {
    const edgeCases: unknown[] = [
      null,
      true,
      false,
      0,
      42,
      Number.NaN,
      Number.POSITIVE_INFINITY,
      'hello\n"world"\t\\',
      [],
      {},
      [1, undefined, Number.NaN, null, { a: 1, skip: undefined }],
      { a: 1, b: undefined, c: [], d: {}, e: new Date("2026-12-01T00:00:00.000Z") },
    ];
    for (const sample of edgeCases) {
      const expected = JSON.stringify(sample, null, 2) ?? "";
      expect(formatJsonPreview(sample, 32_768)).toEqual({ text: expected, truncated: false });
    }

    expect(formatJsonPreview(undefined, 32_768)).toEqual({ text: "", truncated: false });

    const exactSample = { payload: "x".repeat(32_749) };
    const exactFull = JSON.stringify(exactSample, null, 2);
    expect(exactFull.length).toBe(32_768);
    expect(formatJsonPreview(exactSample, 32_768)).toEqual({ text: exactFull, truncated: false });

    const overByOneSample = { payload: "x".repeat(32_750) };
    const overByOneFull = JSON.stringify(overByOneSample, null, 2);
    expect(overByOneFull.length).toBe(32_769);
    expect(formatJsonPreview(overByOneSample, 32_768)).toEqual({
      text: overByOneFull.slice(0, 32_768),
      truncated: true,
    });

    const hugeObj: Record<string, unknown> = {};
    for (let i = 0; i < 600; i++) {
      hugeObj[`k_${i}`] = { v: "z".repeat(1900) };
    }
    const hugeFull = JSON.stringify(hugeObj, null, 2);
    expect(hugeFull.length).toBeGreaterThan(1_100_000);
    const hugePreview = formatJsonPreview(hugeObj, 32_768);
    expect(hugePreview.truncated).toBe(true);
    expect(hugePreview.text).toBe(hugeFull.slice(0, 32_768));
  });

  it("caps huge params at 32,768 chars, copies full JSON, expands via Show full, and resets when switching entries", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });

    accessRef.current = pureAuditorAccess;
    const hugeParams: Record<string, unknown> = {};
    for (let i = 0; i < 600; i++) {
      hugeParams[`entry_${String(i).padStart(4, "0")}`] = { payload: "m".repeat(1900) };
    }
    hugeParams.sentinel = "AUDIT_TAIL_SENTINEL";
    const fullHugeJson = JSON.stringify(hugeParams, null, 2);

    const smallEntry: components["schemas"]["AuditLog"] = {
      id: "aud_small",
      actor_type: "user",
      actor_id: "usr_1",
      actor_role: "tenant_admin",
      ip: "127.0.0.1",
      user_agent: "vitest",
      action: "createProject",
      resource_type: "project",
      resource_id: "prj_1",
      params: { name: "small-proj" },
      result: "success",
      created_at: "2026-12-25T10:00:00Z",
    };
    const hugeEntryA: components["schemas"]["AuditLog"] = {
      ...smallEntry,
      id: "aud_huge_a",
      action: "updateModelGatewaySettings",
      resource_type: "model_gateway",
      resource_id: "mg_a",
      params: hugeParams,
    };
    const hugeEntryB: components["schemas"]["AuditLog"] = {
      ...smallEntry,
      id: "aud_huge_b",
      action: "updateTenant",
      resource_type: "tenant",
      resource_id: "tnt_acme",
      params: { ...hugeParams, second: "SECOND_TAIL_SENTINEL" },
    };

    vi.spyOn(api.auditLogs, "list").mockResolvedValue({
      items: [smallEntry, hugeEntryA, hugeEntryB],
    });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);

    renderTenantAuditRoute("/t/acme/audit");

    await user.click(
      await screen.findByRole("button", { name: i18n.t("audit:actions.createProject") }),
    );
    const smallSheet = await screen.findByRole("dialog");
    expect(smallSheet.querySelector("pre")!.textContent).toContain('"small-proj"');
    expect(
      screen.queryByRole("button", { name: i18n.t("audit:paramsPreview.showFull") }),
    ).toBeNull();
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.close") }));

    await user.click(
      screen.getByRole("button", { name: i18n.t("audit:actions.updateModelGatewaySettings") }),
    );
    const hugeSheet = await screen.findByRole("dialog");
    expect(hugeSheet.querySelector("pre")!.textContent).toHaveLength(32_768);
    expect(hugeSheet.querySelector("pre")!.textContent).not.toContain("AUDIT_TAIL_SENTINEL");

    await user.click(
      screen.getByRole("button", {
        name: `${i18n.t("common:actions.copy")} ${i18n.t("audit:fields.params")}`,
      }),
    );
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(fullHugeJson));

    await user.click(screen.getByRole("button", { name: i18n.t("audit:paramsPreview.showFull") }));
    expect(hugeSheet.querySelector("pre")!.textContent).toContain("AUDIT_TAIL_SENTINEL");
    expect(hugeSheet.querySelector("pre")!.textContent).toBe(fullHugeJson);

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.close") }));

    await user.click(screen.getByRole("button", { name: i18n.t("audit:actions.updateTenant") }));
    const secondSheet = await screen.findByRole("dialog");
    expect(secondSheet.querySelector("pre")!.textContent).toHaveLength(32_768);
    expect(secondSheet.querySelector("pre")!.textContent).not.toContain("SECOND_TAIL_SENTINEL");
    expect(
      screen.getByRole("button", { name: i18n.t("audit:paramsPreview.showFull") }),
    ).toBeVisible();
  });

  it("defers serviceAccountsQuery on mount when no row has an sa_ actor and fetches when the actor picker opens", async () => {
    const user = userEvent.setup();
    accessRef.current = {
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "tenant_admin",
      viaPlatform: false,
      managedProjectIds: [],
    };
    const saList = vi.spyOn(api.serviceAccounts, "list").mockResolvedValue({
      items: [
        {
          id: "sa_ci",
          name: "CI Bot",
          description: "",
          role: "tenant_admin",
          project_ids: [],
          scopes: ["read"],
          status: "active",
          key_count: 0,
          created_at: "2026-10-01T00:00:00Z",
          updated_at: "2026-10-01T00:00:00Z",
        },
      ],
    });
    vi.spyOn(api.auditLogs, "list").mockResolvedValue({
      items: [
        {
          id: "aud_usr",
          actor_type: "user",
          actor_id: "usr_1",
          actor_role: "tenant_admin",
          ip: "127.0.0.1",
          user_agent: "vitest",
          action: "createProject",
          resource_type: "project",
          resource_id: "prj_1",
          params: {},
          result: "success",
          created_at: "2026-12-25T10:00:00Z",
        },
      ],
    });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);

    renderTenantAuditRoute("/t/acme/audit");
    await screen.findByRole("button", { name: i18n.t("audit:actions.createProject") });
    expect(saList).not.toHaveBeenCalled();

    await user.click(screen.getByRole("combobox", { name: i18n.t("audit:fields.actor") }));
    await waitFor(() => expect(saList).toHaveBeenCalledTimes(1));
    expect(await screen.findByRole("option", { name: "CI Bot" })).toBeVisible();
  });

  it("aborts audit export without downloading when session epoch advances during chunked formatting", async () => {
    const user = userEvent.setup();
    accessRef.current = pureAuditorAccess;
    const rows = Array.from({ length: 250 }, (_, i) => ({
      id: `aud_${i}`,
      actor_type: "user" as const,
      actor_id: "usr_1",
      actor_role: "tenant_admin",
      ip: "127.0.0.1",
      user_agent: "vitest",
      action: "createProject",
      resource_type: "project",
      resource_id: `prj_${i}`,
      params: {},
      result: "success" as const,
      created_at: "2026-12-25T10:00:00Z",
    }));
    vi.spyOn(api.auditLogs, "list").mockResolvedValue({ items: rows });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    const saveDownloadSpy = vi.spyOn(downloadMod, "saveDownload").mockImplementation(() => {});

    renderTenantAuditRoute("/t/acme/audit");
    await screen.findAllByRole("button", { name: i18n.t("audit:actions.createProject") });

    await user.click(screen.getByRole("button", { name: i18n.t("audit:export.button") }));
    const csvItem = await screen.findByRole("menuitem", { name: i18n.t("audit:export.csv") });

    const origSetTimeout = globalThis.setTimeout;
    const origCollect = exportAuditMod.collectAuditLogsForExport;
    let formattingStarted = false;
    let advancedDuringChunk = false;
    vi.spyOn(exportAuditMod, "collectAuditLogsForExport").mockImplementation(async (...args) => {
      const res = await origCollect(...args);
      formattingStarted = true;
      return res;
    });
    vi.spyOn(globalThis, "setTimeout").mockImplementation(((
      fn: TimerHandler,
      delay?: number,
      ...args: unknown[]
    ) => {
      if (formattingStarted && delay === 0 && !advancedDuringChunk) {
        advancedDuringChunk = true;
        return origSetTimeout(() => {
          advanceSessionEpoch();
          if (typeof fn === "function") fn(...args);
        }, 0);
      }
      return origSetTimeout(fn, delay, ...args);
    }) as typeof setTimeout);

    await user.click(csvItem);
    await waitFor(() => expect(advancedDuringChunk).toBe(true));
    await new Promise((r) => origSetTimeout(r, 30));
    expect(saveDownloadSpy).not.toHaveBeenCalled();
  });
});
