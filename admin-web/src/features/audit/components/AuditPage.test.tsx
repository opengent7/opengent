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
      });
    });
    expect(auditListSpy).toHaveBeenCalledTimes(0);

    await user.click(screen.getByRole("tab", { name: /操作日志|Operation logs/ }));
    await waitFor(() => expect(auditListSpy).toHaveBeenCalledTimes(1));
  });

  it("renders readable labels for platform pool tenant ID and Wave 1/2 audit actions", async () => {
    vi.spyOn(api.auditLogs, "listPlatform").mockResolvedValue({
      items: [
        {
          id: "aud_1",
          tenant_id: "tnt_0000000000000000000000000p",
          actor_type: "user",
          actor_id: "usr_sa",
          actor_role: "super_admin",
          action: "createAlertChannel",
          resource_type: "alert_channel",
          resource_id: "alc_1",
          result: "success",
          created_at: "2026-12-09T12:00:00Z",
        },
        {
          id: "aud_2",
          tenant_id: "",
          actor_type: "user",
          actor_id: "usr_sa",
          actor_role: "super_admin",
          action: "createTenantOtlpExporter",
          resource_type: "otlp_exporter",
          resource_id: "otl_1",
          result: "success",
          created_at: "2026-12-09T12:01:00Z",
        },
        {
          id: "aud_capability_revision",
          tenant_id: "tnt_acme",
          actor_type: "system",
          actor_id: "lifecycle",
          action: "setInstanceCapabilityDesired",
          resource_type: "instance",
          resource_id: "ins_123",
          result: "success",
          params: { previous_revision: 7, revision: 8 },
          created_at: "2026-12-09T12:02:00Z",
        },
      ],
    } as never);
    vi.spyOn(api.tenants, "list").mockResolvedValue({ items: [] } as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <AuditPage search={{ range: "7d" }} onSearch={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(/^(平台资源池|Platform pool)$/)).toBeVisible();
    expect(screen.getByText(/^(创建告警通道|Create alert channel)$/)).toBeVisible();
    expect(screen.getByText(/^(告警通道|Alert channel)$/)).toBeVisible();
    expect(
      screen.getByText(/^(创建 OTLP 遥测导出器|Create OTLP telemetry exporter)$/),
    ).toBeVisible();
    expect(screen.getByText(/^(OTLP 导出器|OTLP exporter)$/)).toBeVisible();
    const capabilityAction = screen.getByRole("button", {
      name: /更新实例能力目标修订号|Update desired instance capability revision/,
    });
    expect(capabilityAction).toBeVisible();
    await userEvent.setup().click(capabilityAction);
    const details = screen.getByRole("dialog");
    expect(details).toHaveTextContent("lifecycle");
    expect(details).toHaveTextContent(
      /更新实例能力目标修订号|Update desired instance capability revision/,
    );
    expect(details).toHaveTextContent('"previous_revision": 7');
    expect(details).toHaveTextContent('"revision": 8');
  });
});
