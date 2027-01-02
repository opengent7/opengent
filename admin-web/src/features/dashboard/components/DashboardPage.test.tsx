import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import * as dashboardAlertsMod from "~/features/dashboard/alerts";
import {
  CAPACITY_MAX_TARGETS,
  DashboardCapacityChart,
  selectTopCapacityTargets,
} from "~/features/dashboard/components/DashboardCharts";
import {
  DashboardCapacityChartPanel,
  DashboardPage,
} from "~/features/dashboard/components/DashboardPage";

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

const tenantAdminAccess: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

function setupMocks() {
  vi.spyOn(api.targets, "list").mockResolvedValue({
    items: [
      {
        id: "tgt_1",
        name: "main",
        type: "docker",
        visibility: "tenant",
        project_ids: [],
        min_sandbox_level: "standard",
        labels: {},
        status: "ready",
        nodes_total: 1,
        nodes_ready: 1,
        created_at: "2026-12-01T08:00:00Z",
      },
    ],
  } as never);
  vi.spyOn(api.targets, "listNodes").mockResolvedValue({
    items: [
      {
        id: "nod_1",
        hostname: "node-1",
        status: "ready",
        capacity: { cpu_millis: 4000, memory_bytes: 8 * 1024 ** 3, disk_bytes: 40 * 1024 ** 3 },
        used: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 10 * 1024 ** 3 },
      },
    ],
  } as never);
  vi.spyOn(api.instances, "getStats").mockResolvedValue({
    total: 4,
    by_state: { running: 2, hibernated: 1, stopped: 1 },
  });
  vi.spyOn(api.quotas, "getTenant").mockResolvedValue({
    tenant: {
      limits: {},
      usage: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, storage_bytes: 0 },
    },
  } as never);
  vi.spyOn(api.egress, "listRuleRequests").mockResolvedValue({ items: [], total: 0 } as never);
  vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [], total: 0 } as never);
  vi.spyOn(api.customImages, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.llmUsage, "getOverview").mockResolvedValue({
    cost_visible: false,
    totals: {
      request_count: 0,
      failed_count: 0,
      denied_count: 0,
      aborted_count: 0,
      input_tokens: 0,
      output_tokens: 0,
      cache_read_tokens: 0,
      cache_write_tokens: 0,
      avg_latency_ms: 0,
    },
    daily: [],
  } as never);
  vi.spyOn(api.skills, "list").mockResolvedValue({
    items: [
      {
        id: "skl_1",
        name: "code-review",
        description: "Review PRs",
        status: "active",
        updated_at: "2026-12-01T09:00:00Z",
      },
    ],
  } as never);
  vi.spyOn(api.mcpServers, "list").mockResolvedValue({
    items: [
      {
        id: "mcp_1",
        name: "github",
        description: "",
        status: "disabled",
        updated_at: "2026-12-01T08:30:00Z",
      },
    ],
  } as never);
  vi.spyOn(api.agentPlugins, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.instructions, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.subagents, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.members, "listTenant").mockResolvedValue({
    items: [{ user_id: "usr_1", name: "Alice", email: "alice@example.com" }],
  } as never);
  const audit = vi.spyOn(api.auditLogs, "list").mockResolvedValue({
    items: [
      {
        id: "aud_1",
        actor_type: "user",
        actor_id: "usr_1",
        action: "createInstance",
        resource_type: "instance",
        resource_id: "ins_1",
        result: "success",
        created_at: "2026-12-01T10:00:00Z",
      },
    ],
  } as never);
  vi.spyOn(api.system, "getStatus").mockResolvedValue({
    status: "ok",
    checked_at: "2026-12-01T10:00:00Z",
    items: [
      { key: "platform", status: "ok" },
      { key: "targets", status: "ok", ready_count: 1, total_count: 1 },
      { key: "model_gateway", status: "ok" },
      { key: "egress", status: "ok" },
    ],
  });
  const daily = vi.spyOn(api.usage, "getDaily").mockImplementation(async (args) => {
    const days = args?.query?.days ?? 7;
    return {
      items: [
        {
          date: "2026-12-01",
          instance_running_seconds: days === 30 ? 72_000 : 18_000,
          vcpu_seconds: 36_000,
          memory_gib_seconds: 0,
          storage_gib_hours: 0,
          wake_count: 3,
          wake_duration_ms: 9000,
          wake_duration_count: 3,
          wake_failed_count: 1,
        },
      ],
    };
  });
  const ops = vi.spyOn(api.operations, "list").mockImplementation(async (args) => {
    const actorType = args?.query?.actor_type;
    const all = [
      {
        id: "op_user",
        project_id: "prj_1",
        instance_id: "ins_1",
        instance_name: "backend-dev",
        type: "wake" as const,
        status: "succeeded" as const,
        actor_type: "user" as const,
        requested_by: "usr_1",
        error_code: "",
        error_message: "",
        created_at: "2026-12-01T09:50:00Z",
      },
      {
        id: "op_sys",
        project_id: "prj_1",
        instance_id: "ins_2",
        instance_name: "idle-box",
        type: "hibernate" as const,
        status: "succeeded" as const,
        actor_type: "system" as const,
        error_code: "",
        error_message: "",
        created_at: "2026-12-01T09:40:00Z",
      },
    ];
    return { items: actorType ? all.filter((o) => o.actor_type === actorType) : all };
  });
  return { daily, ops, audit };
}

function renderDashboard() {
  accessRef.current = tenantAdminAccess;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <DashboardPage tenant="acme" />,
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
}

it("renders capability tile, wake success rate, system status, localized audit actions and switches trend/task scopes", async () => {
  const user = userEvent.setup();
  const { daily, ops, audit } = setupMocks();
  renderDashboard();

  expect(await screen.findByText("能力与工具")).toBeVisible();
  expect(await screen.findByText("已启用 1")).toBeVisible();

  expect(await screen.findByText(/成功率 75%/)).toBeVisible();

  expect(await screen.findByText("平台服务")).toBeVisible();
  expect(screen.getByText("1 / 1 就绪")).toBeVisible();

  expect(await screen.findByText("创建实例")).toBeVisible();
  expect(audit).toHaveBeenCalledWith(
    expect.objectContaining({
      headers: { "X-OpenGent-Tenant": "acme" },
      query: expect.objectContaining({ page_size: 6, since: expect.any(String) }),
    }),
  );

  expect(await screen.findByText(/唤醒 \/ backend-dev/)).toBeVisible();
  expect(screen.queryByText(/休眠 \/ idle-box/)).toBeNull();
  expect(ops).toHaveBeenCalledWith(
    expect.objectContaining({ query: { page_size: 6, actor_type: "user" } }),
  );

  await user.click(screen.getByRole("button", { name: "全部" }));
  expect(await screen.findByText(/休眠 \/ idle-box/)).toBeVisible();

  await user.click(screen.getByRole("button", { name: "30 天" }));
  expect(await screen.findByText("近 30 天运行时长")).toBeVisible();
  expect(daily).toHaveBeenCalledWith(
    expect.objectContaining({ query: { days: 30, tz: expect.any(String) } }),
  );
});

it("does not query capabilities, operations or audit when the role lacks permissions", async () => {
  const { ops } = setupMocks();
  const skills = vi.spyOn(api.skills, "list");
  const audit = vi.spyOn(api.auditLogs, "list");
  const egress = vi.spyOn(api.egress, "listRuleRequests");
  const providerReqs = vi.spyOn(api.providers, "listRequests");
  const customImages = vi.spyOn(api.customImages, "list");

  accessRef.current = {
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "member",
    viaPlatform: false,
    managedProjectIds: ["prj_1"],
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <DashboardPage tenant="acme" />,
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

  expect(await screen.findByText("机器")).toBeVisible();
  expect(screen.queryByText("能力与工具")).toBeNull();
  expect(screen.queryByText("待我处理")).toBeNull();
  expect(screen.queryByText("最近任务")).toBeNull();
  expect(screen.queryByText("最新动态")).toBeNull();
  expect(skills).not.toHaveBeenCalled();
  expect(ops).not.toHaveBeenCalled();
  expect(audit).not.toHaveBeenCalled();
  expect(egress).not.toHaveBeenCalled();
  expect(providerReqs).not.toHaveBeenCalled();
  expect(customImages).not.toHaveBeenCalled();
});

it("renders empty states and avoids partial capability counts on error", async () => {
  setupMocks();
  vi.spyOn(api.instances, "getStats").mockResolvedValue({ total: 0, by_state: {} });
  vi.spyOn(api.operations, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.mcpServers, "list").mockRejectedValue(new Error("mcp unavailable"));
  renderDashboard();

  expect(await screen.findByText("还没有实例。")).toBeVisible();
  expect(screen.queryByRole("navigation", { name: "实例状态分布" })).toBeNull();
  expect((await screen.findAllByText("暂无记录。")).length).toBeGreaterThanOrEqual(1);
  expect(screen.queryByText("已启用 1")).toBeNull();
});

it("shows compact state filter links including other states and distinguishes all-other from zero instances", async () => {
  setupMocks();
  vi.spyOn(api.instances, "getStats").mockResolvedValue({
    total: 12,
    by_state: { running: 3, hibernated: 2, stopped: 1, failed: 1, unavailable: 2, creating: 3 },
  });
  renderDashboard();

  const stateNav = await screen.findByRole("navigation", { name: "实例状态分布" });
  expect(stateNav).toBeVisible();
  expect(screen.queryByText("还没有实例。")).toBeNull();
  const runningLink = screen.getByRole("link", { name: /运行中\s*3/ });
  expect(runningLink.getAttribute("href")).toContain("/t/acme/instances");
  expect(decodeURIComponent(runningLink.getAttribute("href") ?? "")).toContain('state=["running"]');
  const hibernatedLink = screen.getByRole("link", { name: /已休眠\s*2/ });
  expect(decodeURIComponent(hibernatedLink.getAttribute("href") ?? "")).toContain(
    'state=["hibernated"]',
  );
  const stoppedLink = screen.getByRole("link", { name: /已停止\s*1/ });
  expect(decodeURIComponent(stoppedLink.getAttribute("href") ?? "")).toContain('state=["stopped"]');
  const failedLink = screen.getByRole("link", { name: /失败 \/ 不可用\s*3/ });
  expect(decodeURIComponent(failedLink.getAttribute("href") ?? "")).toContain(
    'state=["failed","unavailable"]',
  );
  expect(stateNav).toHaveTextContent(/其他\s*3/);
});

it("shows other state count when all instances are in transitional states", async () => {
  setupMocks();
  vi.spyOn(api.instances, "getStats").mockResolvedValue({
    total: 3,
    by_state: { creating: 3 },
  });
  renderDashboard();

  const stateNav = await screen.findByRole("navigation", { name: "实例状态分布" });
  expect(stateNav).toHaveTextContent(/其他\s*3/);
  expect(screen.queryByText("还没有实例。")).toBeNull();
});

it("does not show the zero-instances empty hint when instance stats fail to load", async () => {
  setupMocks();
  vi.spyOn(api.instances, "getStats").mockRejectedValue(new Error("stats unavailable"));
  renderDashboard();

  expect((await screen.findAllByRole("alert")).length).toBeGreaterThanOrEqual(1);
  expect(screen.queryByText("还没有实例。")).toBeNull();
  expect(screen.queryByRole("navigation", { name: "实例状态分布" })).toBeNull();
  expect(screen.getByRole("link", { name: /^实例\s*—$/ })).toBeVisible();
});

it("aggregates pending egress, provider requests, and image approvals in the pending actions card without duplicating egress in alerts", async () => {
  setupMocks();
  vi.spyOn(api.egress, "listRuleRequests").mockResolvedValue({ items: [], total: 2 } as never);
  vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [], total: 1 } as never);
  vi.spyOn(api.customImages, "list").mockResolvedValue({
    items: [
      { id: "cim_1", name: "node-22", pending_revisions: 2 },
      { id: "cim_2", name: "py-312", pending_revisions: 1 },
    ],
  } as never);
  renderDashboard();

  expect(await screen.findByText("5 项待处理")).toBeVisible();
  const egressLink = await screen.findByRole("link", { name: /出站放行申请/ });
  expect(egressLink).toHaveAttribute(
    "href",
    expect.stringContaining("/t/acme/config/egress?tab=requests&status=pending"),
  );
  const providerLink = screen.getByRole("link", { name: /Provider 接入申请/ });
  expect(providerLink).toHaveAttribute(
    "href",
    expect.stringContaining("/t/acme/agents?tab=requests"),
  );
  const imageLink = screen.getByRole("link", { name: /待审批的自定义镜像/ });
  expect(imageLink).toHaveAttribute(
    "href",
    expect.stringContaining("/t/acme/config/custom-images?approval=pending"),
  );
  expect(await screen.findByText("一切正常")).toBeVisible();
});

it("surfaces partial pending-queue errors even when another queue has pending items", async () => {
  setupMocks();
  vi.spyOn(api.egress, "listRuleRequests").mockRejectedValue(new Error("egress down"));
  vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [], total: 2 } as never);
  renderDashboard();

  expect(await screen.findByRole("link", { name: /Provider 接入申请/ })).toBeVisible();
  expect(await screen.findByRole("alert")).toBeVisible();
});

it("loads deferred audit and instances namespaces on demand inside DashboardFeeds without raw i18n keys", async () => {
  const { i18n, loadLocale } = await import("~/i18n");
  i18n.removeResourceBundle("zh-CN", "audit");
  i18n.removeResourceBundle("zh-CN", "instances");
  try {
    setupMocks();
    renderDashboard();

    expect(await screen.findByText("创建实例")).toBeVisible();
    expect(await screen.findByText(/唤醒 \/ backend-dev/)).toBeVisible();
    expect(screen.queryByText(/audit:|instances:/)).toBeNull();
  } finally {
    await loadLocale("zh-CN");
  }
});

it("shows a localized retry fallback instead of raw keys when a deferred DashboardFeeds namespace fails, and recovers on retry", async () => {
  const { i18n, loadLocale } = await import("~/i18n");
  const user = userEvent.setup();
  const backend = (
    i18n.services as unknown as {
      backendConnector: {
        backend: {
          read: (
            lng: string,
            ns: string,
            cb: (err: Error | null, data: Record<string, unknown> | null) => void,
          ) => void;
        };
        state: Record<string, number>;
      };
    }
  ).backendConnector;
  const origRead = backend.backend.read.bind(backend.backend);
  backend.backend.read = (lng, ns, cb) => {
    if (lng === "zh-CN" && ns === "audit") {
      cb(new TypeError("Failed to fetch dynamically imported module"), null);
      return;
    }
    origRead(lng, ns, cb);
  };
  i18n.removeResourceBundle("zh-CN", "audit");
  delete backend.state["zh-CN|audit"];
  try {
    setupMocks();
    renderDashboard();

    const retryButtons = await screen.findAllByRole("button", { name: "重试" });
    expect(retryButtons.length).toBeGreaterThanOrEqual(1);
    expect(screen.queryByText(/audit:/)).toBeNull();

    backend.backend.read = origRead;
    await user.click(retryButtons[0]!);
    expect(await screen.findByText("创建实例")).toBeVisible();
    expect(screen.queryByText(/audit:/)).toBeNull();
  } finally {
    backend.backend.read = origRead;
    await loadLocale("zh-CN");
  }
});

it("clears stale DashboardFeeds namespace error and renders localized content on language switch mid-load", async () => {
  const { i18n, loadLocale, setLocale } = await import("~/i18n");
  const backend = (
    i18n.services as unknown as {
      backendConnector: {
        backend: {
          read: (
            lng: string,
            ns: string,
            cb: (err: Error | null, data: Record<string, unknown> | null) => void,
          ) => void;
        };
        state: Record<string, number>;
      };
    }
  ).backendConnector;
  const origRead = backend.backend.read.bind(backend.backend);
  backend.backend.read = (lng, ns, cb) => {
    if (lng === "zh-CN" && ns === "audit") {
      cb(new TypeError("Failed to fetch dynamically imported module"), null);
      return;
    }
    origRead(lng, ns, cb);
  };
  i18n.removeResourceBundle("zh-CN", "audit");
  delete backend.state["zh-CN|audit"];
  try {
    setupMocks();
    renderDashboard();

    expect((await screen.findAllByRole("button", { name: "重试" })).length).toBeGreaterThanOrEqual(
      1,
    );
    expect(screen.queryByText(/audit:/)).toBeNull();

    await setLocale("en-US", false);
    expect(await screen.findByText("Create instance")).toBeVisible();
    expect(screen.queryByText(/audit:/)).toBeNull();
  } finally {
    backend.backend.read = origRead;
    await loadLocale("zh-CN");
    await loadLocale("en-US");
    await setLocale("zh-CN", false);
  }
});

it("computes targetUtilization once per render, maps alert target links via Map, and does not idle-poll listNodes", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  try {
    setupMocks();
    vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        {
          id: "tgt_hot",
          name: "hot-cluster",
          type: "docker",
          visibility: "tenant",
          project_ids: [],
          min_sandbox_level: "standard",
          labels: {},
          status: "ready",
          nodes_total: 1,
          nodes_ready: 0,
          created_at: "2026-12-01T08:00:00Z",
        },
        {
          id: "tgt_hot_dup",
          name: "hot-cluster",
          type: "docker",
          visibility: "tenant",
          project_ids: [],
          min_sandbox_level: "standard",
          labels: {},
          status: "ready",
          nodes_total: 1,
          nodes_ready: 1,
          created_at: "2026-12-01T08:00:00Z",
        },
      ],
    } as never);
    const listNodes = vi.spyOn(api.targets, "listNodes").mockImplementation(
      async (args) =>
        ({
          items:
            args.path.target === "tgt_hot"
              ? [
                  {
                    id: "nod_hot",
                    hostname: "hot-1",
                    status: "not_ready",
                    capacity: {
                      cpu_millis: 4000,
                      memory_bytes: 8 * 1024 ** 3,
                      disk_bytes: 40 * 1024 ** 3,
                    },
                    used: {
                      cpu_millis: 3800,
                      memory_bytes: 7 * 1024 ** 3,
                      disk_bytes: 10 * 1024 ** 3,
                    },
                  },
                ]
              : [],
        }) as never,
    );
    const utilSpy = vi.spyOn(dashboardAlertsMod, "targetUtilization");
    const alertsSpy = vi.spyOn(dashboardAlertsMod, "dashboardAlerts");

    renderDashboard();

    const alertList = await screen.findByRole("list", { name: "告警" });
    const links = Array.from(alertList.querySelectorAll("a"));
    expect(links.length).toBeGreaterThanOrEqual(2);
    expect(links.every((a) => a.getAttribute("href")?.includes("/t/acme/targets/tgt_hot"))).toBe(
      true,
    );
    expect(alertsSpy).not.toHaveBeenCalled();
    expect(utilSpy).toHaveBeenCalled();

    const callsAfterMount = listNodes.mock.calls.length;
    expect(callsAfterMount).toBe(2);

    await vi.advanceTimersByTimeAsync(120_000);
    expect(listNodes.mock.calls.length).toBe(callsAfterMount);
  } finally {
    vi.useRealTimers();
  }
});

it("caps DashboardCapacityChart to top 20 utilized targets while preserving order for <= 20 targets", () => {
  const small = Array.from({ length: 5 }, (_, i) => ({
    name: `small-${i}`,
    cpu: i * 10,
    memory: 10,
  }));
  expect(selectTopCapacityTargets(small)).toEqual(small);

  const large = Array.from({ length: 1000 }, (_, i) => ({
    name: `target-${i}`,
    cpu: i === 500 ? 99 : i % 80,
    memory: i === 750 ? 98 : (i * 3) % 70,
  }));
  const top = selectTopCapacityTargets(large);
  expect(top).toHaveLength(CAPACITY_MAX_TARGETS);
  expect(top[0]?.name).toBe("target-500");
  expect(top[1]?.name).toBe("target-750");

  const origBcr = Element.prototype.getBoundingClientRect;
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
    if (
      this.getAttribute("data-slot") === "chart" ||
      this.classList.contains("recharts-responsive-container")
    ) {
      return {
        width: 640,
        height: 192,
        top: 0,
        left: 0,
        right: 640,
        bottom: 192,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      } as DOMRect;
    }
    return origBcr.call(this);
  });

  const { container, unmount } = render(
    <DashboardCapacityChart
      data={large}
      config={{
        cpu: { label: "CPU", color: "var(--chart-1)" },
        memory: { label: "Memory", color: "var(--chart-2)" },
      }}
      ariaLabel="Capacity"
    />,
  );
  expect(container.querySelectorAll(".recharts-bar-rectangle").length).toBe(
    CAPACITY_MAX_TARGETS * 2,
  );
  expect(container.querySelectorAll("svg *").length).toBeLessThan(300);
  unmount();
});

it("virtualizes 5,000 offline node alerts with fixed stride, aria positions, scrolling to #5,000, keyboard focus, and isolated days toggles", async () => {
  const user = userEvent.setup();
  setupMocks();
  const fiveThousandOffline = Array.from({ length: 5000 }, (_, i) => ({
    id: `nod_${i}`,
    hostname: `very-long-offline-cluster-node-hostname-${i}`,
    status: "not_ready",
    capacity: { cpu_millis: 4000, memory_bytes: 8 * 1024 ** 3, disk_bytes: 40 * 1024 ** 3 },
    used: { cpu_millis: 0, memory_bytes: 0, disk_bytes: 0 },
  }));
  vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: fiveThousandOffline } as never);
  const utilSpy = vi.spyOn(dashboardAlertsMod, "targetUtilization");

  renderDashboard();

  const alertList = await screen.findByRole("list", { name: "告警" });
  const initialItems = Array.from(alertList.querySelectorAll("li"));
  expect(initialItems.length).toBeLessThan(30);
  expect(alertList.querySelectorAll("*").length).toBeLessThan(300);
  expect(screen.getByText("5,000")).toBeVisible();
  expect(initialItems[0]).toHaveAttribute("aria-posinset", "1");
  expect(initialItems[0]).toHaveAttribute("aria-setsize", "5000");
  expect(initialItems[0]?.className).toContain("h-7");

  const firstLink = initialItems[0]?.querySelector("a") as HTMLAnchorElement | null;
  expect(firstLink).not.toBeNull();
  expect(firstLink?.getAttribute("title")).toContain("very-long-offline-cluster-node-hostname-0");
  expect(firstLink?.className).toContain("truncate");
  firstLink?.focus();
  expect(document.activeElement).toBe(firstLink);

  const scrollBox = alertList.parentElement as HTMLDivElement;
  Object.defineProperty(scrollBox, "clientHeight", { value: 240, configurable: true });
  Object.defineProperty(scrollBox, "scrollHeight", { value: 5000 * 28, configurable: true });
  scrollBox.scrollTop = 5000 * 28 - 240;
  fireEvent.scroll(scrollBox);
  await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));

  const bottomItems = Array.from(alertList.querySelectorAll("li"));
  const lastItem = bottomItems.at(-1);
  expect(lastItem).toHaveAttribute("aria-posinset", "5000");
  expect(lastItem).toHaveAttribute("aria-setsize", "5000");
  expect(lastItem?.querySelector("a")?.getAttribute("title")).toContain(
    "very-long-offline-cluster-node-hostname-4999",
  );

  utilSpy.mockClear();
  await user.click(screen.getByRole("button", { name: "30 天" }));
  expect(await screen.findByText("近 30 天运行时长")).toBeVisible();
  expect(utilSpy).not.toHaveBeenCalled();
});

it("recovers DashboardCapacityChartPanel from failed chunk import via manual retry and online reconnect without reload", async () => {
  const user = userEvent.setup();
  const sampleData = [{ name: "main", cpu: 50, memory: 50 }];
  const sampleConfig = {
    cpu: { label: "CPU", color: "var(--chart-1)" },
    memory: { label: "Memory", color: "var(--chart-2)" },
  };
  const MockChart = ({ ariaLabel }: { ariaLabel: string }) => (
    <div data-testid="recovered-capacity-chart">{ariaLabel}</div>
  );

  const retryLoader = vi
    .fn<() => Promise<{ default: typeof MockChart }>>()
    .mockRejectedValueOnce(new TypeError("Failed to fetch dynamically imported module"))
    .mockResolvedValueOnce({ default: MockChart });

  const view1 = render(
    <DashboardCapacityChartPanel
      data={sampleData}
      config={sampleConfig}
      ariaLabel="Capacity Retry"
      load={retryLoader as never}
    />,
  );
  const retryBtn = await screen.findByRole("button", { name: "重试" });
  await user.click(retryBtn);
  expect(await screen.findByTestId("recovered-capacity-chart")).toHaveTextContent("Capacity Retry");
  expect(retryLoader).toHaveBeenCalledTimes(2);
  view1.unmount();

  const onlineLoader = vi
    .fn<() => Promise<{ default: typeof MockChart }>>()
    .mockRejectedValueOnce(new TypeError("Failed to fetch dynamically imported module"))
    .mockResolvedValueOnce({ default: MockChart });

  const view2 = render(
    <DashboardCapacityChartPanel
      data={sampleData}
      config={sampleConfig}
      ariaLabel="Capacity Online"
      load={onlineLoader as never}
    />,
  );
  expect(await screen.findByRole("button", { name: "重试" })).toBeVisible();
  window.dispatchEvent(new Event("online"));
  expect(await screen.findByTestId("recovered-capacity-chart")).toHaveTextContent(
    "Capacity Online",
  );
  expect(onlineLoader).toHaveBeenCalledTimes(2);
  view2.unmount();
});
