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
import { AuditPage } from "~/features/audit/components/AuditPage";
import { RANGES } from "~/features/audit/range";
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
    await screen.findByText(/还没有经 Gateway 代理发出的请求记录|No proxy requests/);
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
      await user.type(serverFilter, "abc");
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
