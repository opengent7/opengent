import "~/i18n";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { InstanceDetailPage } from "~/features/instances/components/InstanceDetailPage";

vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: (): TenantAccess => ({
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  }),
  useCurrentTenant: () => ({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    default_timezone: "UTC",
    security_policy: { break_glass_approval: "notify" },
  }),
  useMe: () => ({
    user: { id: "usr_admin", email: "admin@acme.test", name: "Admin", is_super_admin: false },
  }),
}));

vi.mock("~/features/instances/components/InstanceAgentVersionsCard", () => ({
  InstanceAgentVersionsCard: () => null,
}));
vi.mock("~/features/instances/components/InstanceCapabilitiesCard", () => ({
  InstanceCapabilitiesCard: () => null,
}));
vi.mock("~/features/instances/components/InstanceSecretBindingsCard", () => ({
  InstanceSecretBindingsCard: () => null,
}));
vi.mock("~/features/instances/components/InstanceSnapshotsCard", () => ({
  InstanceSnapshotsCard: () => null,
}));
vi.mock("~/features/instances/components/InstanceActivityCard", () => ({
  InstanceActivityCard: () => null,
}));
vi.mock("~/features/instances/components/InstanceLogsCard", () => ({
  InstanceLogsCard: () => null,
}));
vi.mock("~/features/breakGlass/components/InstanceBreakGlassCard", () => ({
  InstanceBreakGlassCard: () => null,
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function renderPage() {
  const rootRoute = createRootRoute({ component: Outlet });
  const listRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/instances",
    component: () => null,
  });
  const detailRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/instances/$instanceId",
    component: () => <InstanceDetailPage tenant="acme" instanceId="ins_1" />,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([listRoute, detailRoute]),
    history: createMemoryHistory({ initialEntries: ["/t/acme/instances/ins_1"] }),
  });
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return qc;
}

describe("InstanceDetailPage revokeSessions", () => {
  it("confirms and revokes all active sessions from the overflow menu", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.instances, "get").mockResolvedValue({
      id: "ins_1",
      name: "dev-box",
      project_id: "prj_1",
      owner_id: "usr_1",
      state: "running",
      desired_state: "running",
      instance_class: "standard-2c4g",
      resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
      runtime_version_id: "rt_1",
      pinned: false,
      created_at: "2026-10-10T08:00:00Z",
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    const revokeSpy = vi
      .spyOn(api.instances, "revokeSessions")
      .mockResolvedValue({ status: "revoked", revoked_count: 2 } as never);

    renderPage();
    expect(await screen.findByText("dev-box")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "更多操作" }));
    await user.click(await screen.findByRole("menuitem", { name: "吊销全部会话" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText("吊销 dev-box 内的全部会话？")).toBeVisible();
    await user.click(within(dialog).getByRole("button", { name: "吊销全部会话" }));

    await waitFor(() =>
      expect(revokeSpy).toHaveBeenCalledWith({
        path: { instance: "ins_1" },
        headers: { "X-OpenGent-Tenant": "acme" },
      }),
    );
  });

  it("renames an instance from the overflow menu", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.instances, "get").mockResolvedValue({
      id: "ins_1",
      name: "dev-box",
      project_id: "prj_1",
      owner_id: "usr_1",
      state: "running",
      desired_state: "running",
      instance_class: "standard-2c4g",
      resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
      runtime_version_id: "rt_1",
      pinned: false,
      created_at: "2026-10-10T08:00:00Z",
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    const updateSpy = vi
      .spyOn(api.instances, "update")
      .mockResolvedValue({ id: "ins_1", name: "payments-api" } as never);

    renderPage();
    expect(await screen.findByText("dev-box")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "更多操作" }));
    await user.click(await screen.findByRole("menuitem", { name: "重命名" }));

    const dialog = await screen.findByRole("dialog");
    const input = within(dialog).getByLabelText("实例名称");
    await user.clear(input);
    await user.type(input, "payments-api");
    await user.click(within(dialog).getByRole("button", { name: "保存" }));

    await waitFor(() =>
      expect(updateSpy).toHaveBeenCalledWith({
        path: { instance: "ins_1" },
        headers: { "X-OpenGent-Tenant": "acme" },
        body: { name: "payments-api" },
      }),
    );
  });

  it("closes an open rename dialog when the instance refreshes into reclaiming or archived state", async () => {
    const user = userEvent.setup();
    const runningInst = {
      id: "ins_1",
      name: "dev-box",
      project_id: "prj_1",
      owner_id: "usr_1",
      state: "running",
      desired_state: "running",
      instance_class: "standard-2c4g",
      resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
      runtime_version_id: "rt_1",
      pinned: false,
      created_at: "2026-10-10T08:00:00Z",
    };
    const getSpy = vi.spyOn(api.instances, "get").mockResolvedValue(runningInst as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);

    const qc = renderPage();
    expect(await screen.findByText("dev-box")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "更多操作" }));
    await user.click(await screen.findByRole("menuitem", { name: "重命名" }));
    expect(await screen.findByRole("dialog")).toBeVisible();

    // Instance refreshes into reclaiming -> open rename dialog must close immediately.
    getSpy.mockResolvedValue({ ...runningInst, state: "reclaiming" } as never);
    await qc.invalidateQueries();
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    // Transitioning back to running later must not unexpectedly reopen the dismissed dialog.
    getSpy.mockResolvedValue(runningInst as never);
    await qc.invalidateQueries();
    await waitFor(() => expect(getSpy).toHaveBeenCalledTimes(3));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("hides redundant forceDelete when effective deletion grace period is 0 and shows it when > 0", async () => {
    const user = userEvent.setup();
    const baseInst = {
      id: "ins_1",
      name: "dev-box",
      project_id: "prj_1",
      owner_id: "usr_1",
      state: "running",
      desired_state: "running",
      instance_class: "standard-2c4g",
      resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
      runtime_version_id: "rt_1",
      pinned: false,
      created_at: "2026-10-10T08:00:00Z",
    };
    vi.spyOn(api.instances, "get").mockResolvedValue(baseInst as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    const effSpy = vi
      .spyOn(api.lifecyclePolicies, "getEffective")
      .mockResolvedValue({ values: { deletion_grace_hours: 0 } } as never);

    const qc = renderPage();
    expect(await screen.findByText("dev-box")).toBeVisible();
    await waitFor(() => expect(effSpy).toHaveBeenCalled());

    await user.click(screen.getByRole("button", { name: "更多操作" }));
    expect(await screen.findByRole("menuitem", { name: "删除" })).toBeVisible();
    expect(screen.queryByRole("menuitem", { name: "立即删除" })).not.toBeInTheDocument();

    await user.keyboard("{Escape}");
    effSpy.mockResolvedValue({ values: { deletion_grace_hours: 24 } } as never);
    await qc.invalidateQueries();
    await waitFor(() => expect(effSpy).toHaveBeenCalledTimes(2));

    await user.click(screen.getByRole("button", { name: "更多操作" }));
    expect(await screen.findByRole("menuitem", { name: "删除" })).toBeVisible();
    expect(await screen.findByRole("menuitem", { name: "立即删除" })).toBeVisible();
  });
});
