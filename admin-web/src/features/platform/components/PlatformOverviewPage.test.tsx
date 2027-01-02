import "~/i18n";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { platformKeys } from "~/features/platform/api";
import { PlatformOverviewPage } from "~/features/platform/components/PlatformOverviewPage";

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
});

vi.mock("~/hooks/useTimeZoneFormats", () => ({
  useTimeZoneFormats: () => ({
    timeZone: "UTC",
    formatDate: (v: string) => v.slice(0, 10),
    formatDateTime: (v: string) => v,
  }),
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function buildOverviewPayload(options?: {
  days?: number;
  tenantsSuspended?: number;
  pendingSignups?: number;
}) {
  const days = options?.days ?? 7;
  const tenantsSuspended = options?.tenantsSuspended ?? 1;
  const pendingSignups = options?.pendingSignups ?? 1;
  return {
    counts: {
      tenants_total: 2,
      tenants_active: 2 - tenantsSuspended,
      tenants_suspended: tenantsSuspended,
      tenants_deleting: 0,
      signup_requests_pending: pendingSignups,
      projects_total: 4,
      projects_active: 3,
      users_total: 12,
      users_active: 10,
    },
    instances: {
      total: 6,
      by_state: { running: 3, hibernated: 2, stopped: 1 },
      running_cpu_millis: 6000,
      running_memory_bytes: 12 * 1024 ** 3,
    },
    targets: {
      tenant_targets_total: 2,
      tenant_targets_ready: 2,
      tenant_nodes_total: 3,
      tenant_nodes_ready: 3,
      pool_targets_total: 1,
      pool_targets_ready: 1,
      pool_nodes_total: 2,
      pool_nodes_ready: 2,
    },
    image_builds: { active: 1, failed_24h: 0 },
    daily: Array.from({ length: days }, (_, idx) => ({
      date: `2026-12-${String((idx % 28) + 1).padStart(2, "0")}`,
      instance_running_seconds: 10800,
      vcpu_seconds: 21600,
      memory_gib_seconds: 43200,
      storage_gib_hours: 100,
      wake_count: 5,
      wake_duration_ms: 8000,
      wake_duration_count: 4,
      wake_failed_count: 1,
    })),
    top_tenants: [
      {
        id: "tnt_acme",
        slug: "acme",
        name: "Acme",
        status: "active" as const,
        projects_count: 3,
        instances_total: 5,
        running_instances: 3,
        running_cpu_millis: 6000,
        running_memory_bytes: 12 * 1024 ** 3,
        created_at: "2026-10-10T08:00:00Z",
      },
      {
        id: "tnt_globex",
        slug: "globex",
        name: "Globex",
        status: (tenantsSuspended > 0 ? "suspended" : "active") as "suspended" | "active",
        projects_count: 1,
        instances_total: 1,
        running_instances: 0,
        running_cpu_millis: 0,
        running_memory_bytes: 0,
        created_at: "2026-10-12T08:00:00Z",
      },
    ],
    system_status: {
      status: "ok" as const,
      checked_at: "2026-12-02T08:00:00Z",
      items: [
        { key: "database" as const, status: "ok" as const },
        { key: "queue" as const, status: "ok" as const },
        { key: "tunnel" as const, status: "ok" as const },
        { key: "model_gateway" as const, status: "ok" as const },
        { key: "object_store" as const, status: "ok" as const },
        { key: "registry" as const, status: "ok" as const },
        { key: "image_build" as const, status: "disabled" as const },
        { key: "pool_targets" as const, status: "ok" as const, ready_count: 1, total_count: 1 },
      ],
    },
  };
}

function setupPlatformOverviewMocks(options?: {
  tenantsSuspended?: number;
  pendingSignups?: number;
}) {
  const getOverview = vi
    .spyOn(api.platform, "getOverview")
    .mockImplementation(async (args?: { query?: { days?: number; tz?: string } }) =>
      buildOverviewPayload({
        days: args?.query?.days ?? 7,
        tenantsSuspended: options?.tenantsSuspended ?? 1,
        pendingSignups: options?.pendingSignups ?? 1,
      }),
    );

  const listTenants = vi.spyOn(api.tenants, "list").mockResolvedValue({
    items: [
      {
        id: "tnt_globex",
        slug: "globex",
        name: "Globex",
        status: "suspended",
        plan_id: "pln_free",
        quota_overrides: {},
        quotas: {},
        default_locale: "zh-CN",
        default_timezone: "Asia/Shanghai",
        branding: {},
        security_policy: { min_sandbox_level: "standard", allow_member_capabilities: false },
        created_at: "2026-10-12T08:00:00Z",
      },
    ],
    total: 1,
  });

  const listRuntimes = vi.spyOn(api.runtimes, "list").mockResolvedValue({
    items: [
      {
        id: "rt_1",
        version: "0.4.2",
        image: `registry.example.com/runtime@sha256:${"a".repeat(64)}`,
        t3_version: "0.1.13",
        runtime_agent_version: "0.4.2",
        min_client_version: "0.3.0",
        agent_constraints: {},
        features: ["trusted_issuer"],
        status: "published",
        is_default: true,
        blocked_reason: "",
        created_at: "2026-11-20T08:00:00Z",
      },
    ],
  });

  const listAgents = vi.spyOn(api.agents, "list").mockResolvedValue({
    items: [
      {
        id: "agt_1",
        key: "claude-code",
        kind: "builtin",
        display_name: "Claude Code",
        t3_provider: "claude",
        executable: "claude",
        env_requirements: ["ANTHROPIC_API_KEY"],
        auth_methods: ["api_key"],
        enabled_by_default: true,
      },
    ],
  });

  vi.spyOn(api.platform, "listSignupRequests").mockResolvedValue({
    items: [
      {
        id: "sreq_1",
        email: "founder@newco.example",
        name: "Founder",
        tenant_name: "NewCo",
        tenant_slug: "newco",
        status: "pending_approval",
        reject_reason: "",
        created_at: "2026-12-01T08:00:00Z",
      },
    ],
  });

  const listPlatformProjects = vi.spyOn(api.platform, "listProjects");
  const listPlatformUsers = vi.spyOn(api.platform, "listUsers");

  return {
    getOverview,
    listTenants,
    listRuntimes,
    listAgents,
    listPlatformProjects,
    listPlatformUsers,
  };
}

function renderPlatformOverview() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: PlatformOverviewPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([page]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { client };
}

describe("PlatformOverviewPage", () => {
  it("renders cross-tenant metrics, 7d/30d trend, top tenants, infrastructure components and avoids audit-logged list endpoints", async () => {
    const user = userEvent.setup();
    const { getOverview, listPlatformProjects, listPlatformUsers } = setupPlatformOverviewMocks();
    renderPlatformOverview();

    expect(await screen.findByText("1 个正常，1 个已暂停")).toBeVisible();
    expect(await screen.findByText("3 个活跃项目，10 / 12 位用户")).toBeVisible();
    const stateSummary = await screen.findByLabelText("全平台实例状态分布");
    expect(stateSummary).toHaveTextContent(/运行中\s*3/);
    expect(stateSummary).toHaveTextContent(/已休眠\s*2/);
    expect(stateSummary).toHaveTextContent(/已停止\s*1/);
    expect(await screen.findByText("6 vCPU")).toBeVisible();

    expect(await screen.findByText("租户 Globex 已暂停")).toBeVisible();
    expect(await screen.findByText("1 条新租户注册申请待审批")).toBeVisible();

    expect(await screen.findByText(/成功率 80%/)).toBeVisible();

    expect(await screen.findByText("Acme")).toBeVisible();
    expect(await screen.findByText("平台数据库")).toBeVisible();
    expect(await screen.findByText("实例任务队列")).toBeVisible();
    expect(await screen.findByText("NewCo")).toBeVisible();
    expect(await screen.findByText("Claude Code")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "30 天" }));
    expect(await screen.findByText("全平台近 30 天运行时长")).toBeVisible();
    expect(getOverview).toHaveBeenCalledWith(
      expect.objectContaining({ query: { days: 30, tz: "UTC" } }),
    );

    expect(listPlatformProjects).not.toHaveBeenCalled();
    expect(listPlatformUsers).not.toHaveBeenCalled();
  });

  it("shows failed and other instance states, distinguishes zero instances, and omits empty hint on overview error", async () => {
    setupPlatformOverviewMocks();
    vi.spyOn(api.platform, "getOverview").mockResolvedValueOnce({
      counts: {
        tenants_total: 1,
        tenants_active: 1,
        tenants_suspended: 0,
        tenants_deleting: 0,
        signup_requests_pending: 0,
        projects_total: 1,
        projects_active: 1,
        users_total: 1,
        users_active: 1,
      },
      instances: {
        total: 5,
        by_state: { failed: 1, unavailable: 1, creating: 3 },
        running_cpu_millis: 0,
        running_memory_bytes: 0,
      },
      targets: {
        tenant_targets_total: 1,
        tenant_targets_ready: 1,
        tenant_nodes_total: 1,
        tenant_nodes_ready: 1,
        pool_targets_total: 0,
        pool_targets_ready: 0,
        pool_nodes_total: 0,
        pool_nodes_ready: 0,
      },
      image_builds: { active: 0, failed_24h: 0 },
      daily: [],
      top_tenants: [],
      system_status: { status: "ok", checked_at: "2026-12-01T10:00:00Z", items: [] },
    } as never);
    renderPlatformOverview();

    const stateSummary = await screen.findByLabelText("全平台实例状态分布");
    expect(stateSummary).toHaveTextContent(/失败 \/ 不可用\s*2/);
    expect(stateSummary).toHaveTextContent(/其他\s*3/);
    expect(screen.queryByText("全平台还没有实例。")).toBeNull();

    cleanup();
    vi.restoreAllMocks();
    setupPlatformOverviewMocks();
    vi.spyOn(api.platform, "getOverview").mockRejectedValueOnce(new Error("overview failed"));
    renderPlatformOverview();

    expect((await screen.findAllByRole("alert")).length).toBeGreaterThanOrEqual(1);
    expect(screen.queryByText("全平台还没有实例。")).toBeNull();
    expect(screen.queryByLabelText("全平台实例状态分布")).toBeNull();
  });

  it("caps the agent catalog feed to FEED_LIMIT (5) items for large catalogs", async () => {
    setupPlatformOverviewMocks();
    vi.spyOn(api.agents, "list").mockResolvedValue({
      items: Array.from({ length: 25 }, (_, i) => ({
        id: `agt_${i}`,
        key: `agent-${String(i).padStart(2, "0")}`,
        kind: "builtin" as const,
        display_name: `Agent ${String(i).padStart(2, "0")}`,
        t3_provider: "claude",
        executable: "agent",
        env_requirements: [],
        auth_methods: ["api_key"],
        enabled_by_default: true,
      })),
    });

    renderPlatformOverview();
    expect(await screen.findByText("Agent 00")).toBeVisible();
    expect(screen.getByText("Agent 04")).toBeVisible();
    expect(screen.queryByText("Agent 05")).toBeNull();
  });

  it("skips suspended tenants fetch on cold mount when tenants_suspended is 0 and renders alerts immediately", async () => {
    const { listTenants } = setupPlatformOverviewMocks({
      tenantsSuspended: 0,
      pendingSignups: 0,
    });
    vi.spyOn(api.platform, "listSignupRequests").mockResolvedValue({ items: [] });

    renderPlatformOverview();

    expect(await screen.findByText("2 个正常，0 个已暂停")).toBeVisible();
    expect((await screen.findAllByText("一切正常")).length).toBeGreaterThanOrEqual(1);
    expect(listTenants).not.toHaveBeenCalled();

    cleanup();
    vi.restoreAllMocks();

    const second = setupPlatformOverviewMocks({
      tenantsSuspended: 0,
      pendingSignups: 1,
    });
    renderPlatformOverview();

    expect(await screen.findByText("1 条新租户注册申请待审批")).toBeVisible();
    expect(second.listTenants).not.toHaveBeenCalled();
  });

  it("does not fetch suspended tenants on manual retry when tenants_suspended is 0", async () => {
    const user = userEvent.setup();
    const { getOverview, listRuntimes, listTenants } = setupPlatformOverviewMocks({
      tenantsSuspended: 0,
      pendingSignups: 1,
    });
    listRuntimes.mockRejectedValueOnce(new Error("runtimes failed"));

    renderPlatformOverview();

    expect(await screen.findByText("2 个正常，0 个已暂停")).toBeVisible();
    expect((await screen.findAllByRole("alert")).length).toBeGreaterThanOrEqual(1);
    expect(listTenants).not.toHaveBeenCalled();

    const retryButtons = screen.getAllByRole("button", { name: "重试" });
    await user.click(retryButtons[0]!);

    expect(await screen.findByText("1 条新租户注册申请待审批")).toBeVisible();
    await waitFor(() => {
      expect(screen.queryAllByRole("alert")).toHaveLength(0);
    });
    expect(getOverview).toHaveBeenCalledTimes(2);
    expect(listRuntimes).toHaveBeenCalledTimes(2);
    expect(listTenants).not.toHaveBeenCalled();

    cleanup();
    vi.restoreAllMocks();

    const second = setupPlatformOverviewMocks({
      tenantsSuspended: 0,
      pendingSignups: 1,
    });
    second.getOverview.mockRejectedValueOnce(new Error("overview cold failure"));

    renderPlatformOverview();

    expect((await screen.findAllByRole("alert")).length).toBeGreaterThanOrEqual(1);
    expect(second.listTenants).not.toHaveBeenCalled();

    const coldRetryButtons = screen.getAllByRole("button", { name: "重试" });
    await user.click(coldRetryButtons[0]!);

    expect(await screen.findByText("2 个正常，0 个已暂停")).toBeVisible();
    expect(await screen.findByText("1 条新租户注册申请待审批")).toBeVisible();
    await waitFor(() => {
      expect(screen.queryAllByRole("alert")).toHaveLength(0);
    });
    expect(second.listTenants).not.toHaveBeenCalled();
  });

  it("fetches suspended tenants and retries on failure when tenants_suspended > 0", async () => {
    const user = userEvent.setup();
    const { listTenants } = setupPlatformOverviewMocks({
      tenantsSuspended: 1,
      pendingSignups: 0,
    });
    listTenants.mockRejectedValueOnce(new Error("suspended fetch failed"));

    renderPlatformOverview();

    expect((await screen.findAllByRole("alert")).length).toBe(2);
    expect(listTenants).toHaveBeenCalledTimes(1);

    const retryButtons = screen.getAllByRole("button", { name: "重试" });
    await user.click(retryButtons[0]!);

    expect(await screen.findByText("租户 Globex 已暂停")).toBeVisible();
    expect(listTenants).toHaveBeenCalledTimes(2);
    await waitFor(() => {
      expect(screen.queryAllByRole("alert")).toHaveLength(0);
    });
  });

  it("clears stale suspended rows and skips refetch when tenants_suspended transitions from 1 to 0", async () => {
    const { getOverview, listTenants } = setupPlatformOverviewMocks({
      tenantsSuspended: 1,
      pendingSignups: 1,
    });
    const { client } = renderPlatformOverview();

    expect(await screen.findByText("租户 Globex 已暂停")).toBeVisible();
    expect(listTenants).toHaveBeenCalledTimes(1);

    getOverview.mockImplementation(async (args?: { query?: { days?: number; tz?: string } }) =>
      buildOverviewPayload({
        days: args?.query?.days ?? 7,
        tenantsSuspended: 0,
        pendingSignups: 1,
      }),
    );

    await client.refetchQueries({ queryKey: platformKeys.overviewAll() });

    expect(await screen.findByText("2 个正常，0 个已暂停")).toBeVisible();
    expect(screen.getByText("1 条新租户注册申请待审批")).toBeVisible();
    expect(screen.queryByText("租户 Globex 已暂停")).toBeNull();
    expect(listTenants).toHaveBeenCalledTimes(1);
  });

  it("suppresses stale suspended tenant error when tenants_suspended transitions from 1 to 0", async () => {
    const { getOverview, listTenants } = setupPlatformOverviewMocks({
      tenantsSuspended: 1,
      pendingSignups: 1,
    });
    listTenants.mockRejectedValue(new Error("suspended fetch failed"));

    const { client } = renderPlatformOverview();

    expect((await screen.findAllByRole("alert")).length).toBe(2);
    expect(listTenants).toHaveBeenCalledTimes(1);

    getOverview.mockImplementation(async (args?: { query?: { days?: number; tz?: string } }) =>
      buildOverviewPayload({
        days: args?.query?.days ?? 7,
        tenantsSuspended: 0,
        pendingSignups: 1,
      }),
    );

    await client.refetchQueries({ queryKey: platformKeys.overviewAll() });

    expect(await screen.findByText("2 个正常，0 个已暂停")).toBeVisible();
    expect(await screen.findByText("1 条新租户注册申请待审批")).toBeVisible();
    expect(screen.queryAllByRole("alert")).toHaveLength(0);
    expect(listTenants).toHaveBeenCalledTimes(1);
  });

  it("automatically fetches suspended tenants when tenants_suspended transitions from 0 to 1 on overview refetch", async () => {
    const user = userEvent.setup();
    const { getOverview, listTenants } = setupPlatformOverviewMocks({
      tenantsSuspended: 0,
      pendingSignups: 1,
    });
    const { client } = renderPlatformOverview();

    expect(await screen.findByText("2 个正常，0 个已暂停")).toBeVisible();
    expect(await screen.findByText("1 条新租户注册申请待审批")).toBeVisible();
    expect(listTenants).not.toHaveBeenCalled();

    getOverview.mockImplementation(async (args?: { query?: { days?: number; tz?: string } }) =>
      buildOverviewPayload({
        days: args?.query?.days ?? 7,
        tenantsSuspended: 1,
        pendingSignups: 1,
      }),
    );

    await client.refetchQueries({ queryKey: platformKeys.overviewAll() });

    expect(await screen.findByText("租户 Globex 已暂停")).toBeVisible();
    expect(listTenants).toHaveBeenCalledTimes(1);
    expect(listTenants).toHaveBeenCalledWith(
      expect.objectContaining({
        query: { page_size: 20, status: "suspended", include_total: true },
      }),
    );

    cleanup();
    vi.restoreAllMocks();

    const retryCase = setupPlatformOverviewMocks({
      tenantsSuspended: 1,
      pendingSignups: 0,
    });
    retryCase.getOverview.mockRejectedValueOnce(new Error("overview cold failure"));

    renderPlatformOverview();

    expect((await screen.findAllByRole("alert")).length).toBeGreaterThanOrEqual(1);
    expect(retryCase.listTenants).not.toHaveBeenCalled();

    const retryButtons = screen.getAllByRole("button", { name: "重试" });
    await user.click(retryButtons[0]!);

    expect(await screen.findByText("租户 Globex 已暂停")).toBeVisible();
    expect(retryCase.listTenants).toHaveBeenCalledTimes(1);
  });

  it("evicts cached suspended tenants on 1 -> 0 so re-entering 1 within staleTime fetches fresh data", async () => {
    const { getOverview, listTenants } = setupPlatformOverviewMocks({
      tenantsSuspended: 1,
      pendingSignups: 1,
    });
    const { client } = renderPlatformOverview();

    expect(await screen.findByText("租户 Globex 已暂停")).toBeVisible();
    expect(listTenants).toHaveBeenCalledTimes(1);

    await client.refetchQueries({ queryKey: platformKeys.overviewAll() });
    expect(screen.getByText("租户 Globex 已暂停")).toBeVisible();
    expect(listTenants).toHaveBeenCalledTimes(1);

    getOverview.mockImplementation(async (args?: { query?: { days?: number; tz?: string } }) =>
      buildOverviewPayload({
        days: args?.query?.days ?? 7,
        tenantsSuspended: 0,
        pendingSignups: 1,
      }),
    );

    await client.refetchQueries({ queryKey: platformKeys.overviewAll() });

    expect(await screen.findByText("2 个正常，0 个已暂停")).toBeVisible();
    expect(screen.queryByText("租户 Globex 已暂停")).toBeNull();
    expect(listTenants).toHaveBeenCalledTimes(1);

    listTenants.mockResolvedValue({
      items: [
        {
          id: "tnt_initech",
          slug: "initech",
          name: "Initech",
          status: "suspended",
          plan_id: "pln_free",
          quota_overrides: {},
          quotas: {},
          default_locale: "zh-CN",
          default_timezone: "Asia/Shanghai",
          branding: {},
          security_policy: { min_sandbox_level: "standard", allow_member_capabilities: false },
          created_at: "2026-10-15T08:00:00Z",
        },
      ],
      total: 1,
    });
    getOverview.mockImplementation(async (args?: { query?: { days?: number; tz?: string } }) =>
      buildOverviewPayload({
        days: args?.query?.days ?? 7,
        tenantsSuspended: 1,
        pendingSignups: 1,
      }),
    );

    await client.refetchQueries({ queryKey: platformKeys.overviewAll() });

    expect(await screen.findByText("租户 Initech 已暂停")).toBeVisible();
    expect(screen.queryByText("租户 Globex 已暂停")).toBeNull();
    expect(listTenants).toHaveBeenCalledTimes(2);
  });
});
