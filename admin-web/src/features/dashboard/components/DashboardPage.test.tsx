import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { DashboardPage } from "~/features/dashboard/components/DashboardPage";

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
  vi.spyOn(api.members, "listTenant").mockResolvedValue({
    items: [{ user_id: "usr_1", name: "Alice", email: "alice@example.com" }],
  } as never);
  vi.spyOn(api.auditLogs, "list").mockResolvedValue({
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
  return { daily, ops };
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
  const { daily, ops } = setupMocks();
  renderDashboard();

  // 第 5 格：能力与工具（总数 2，已启用 1）。
  expect(await screen.findByText("能力与工具")).toBeVisible();
  expect(await screen.findByText("已启用 1")).toBeVisible();

  // 唤醒成功率：3 成功 / (3 + 1) = 75%。
  expect(await screen.findByText(/唤醒成功率 75%/)).toBeVisible();

  // 系统状态卡片（SaaS 汇总项“平台服务”）。
  expect(await screen.findByText("平台服务")).toBeVisible();
  expect(screen.getByText("1 / 1 就绪")).toBeVisible();

  // 审计动作码本地化：createInstance -> 创建实例。
  expect(await screen.findByText("创建实例")).toBeVisible();

  // 最近任务默认只看人工发起（不含 idle-box），切换到“全部”后包含系统休眠任务。
  expect(await screen.findByText(/唤醒 · backend-dev/)).toBeVisible();
  expect(screen.queryByText(/休眠 · idle-box/)).toBeNull();
  expect(ops).toHaveBeenCalledWith({ query: { page_size: 6, actor_type: "user" } });

  await user.click(screen.getByRole("button", { name: "全部" }));
  expect(await screen.findByText(/休眠 · idle-box/)).toBeVisible();

  // 趋势 7 天 / 30 天切换。
  await user.click(screen.getByRole("button", { name: "30 天" }));
  expect(await screen.findByText("近 30 天运行时长")).toBeVisible();
  expect(daily).toHaveBeenCalledWith({ query: { days: 30, tz: expect.any(String) } });
});

it("does not query capabilities, operations or audit when the role lacks permissions", async () => {
  const { ops } = setupMocks();
  const skills = vi.spyOn(api.skills, "list");
  const audit = vi.spyOn(api.auditLogs, "list");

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

  expect(await screen.findByText("执行目标")).toBeVisible();
  expect(screen.queryByText("能力与工具")).toBeNull();
  expect(screen.queryByText("最近任务")).toBeNull();
  expect(screen.queryByText("最新动态")).toBeNull();
  expect(skills).not.toHaveBeenCalled();
  expect(ops).not.toHaveBeenCalled();
  expect(audit).not.toHaveBeenCalled();
});

it("renders empty states and avoids partial capability counts on error", async () => {
  setupMocks();
  vi.spyOn(api.instances, "getStats").mockResolvedValue({ total: 0, by_state: {} });
  vi.spyOn(api.operations, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.mcpServers, "list").mockRejectedValue(new Error("mcp unavailable"));
  renderDashboard();

  expect(await screen.findByText("还没有实例。")).toBeVisible();
  expect((await screen.findAllByText("暂无记录。")).length).toBeGreaterThanOrEqual(1);
  // MCP 请求失败时不把仅剩的 Skill 数量当作全量展示。
  expect(screen.queryByText("已启用 1")).toBeNull();
});
