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
import { i18n } from "~/i18n";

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

    getSpy.mockResolvedValue({ ...runningInst, state: "reclaiming" } as never);
    await qc.invalidateQueries();
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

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

  it("displays full T3 identity, all three restart alerts, policy digests, lifecycle timestamps, rebuild warning, and capability gating", async () => {
    const listCapsSpy = vi.spyOn(api.capabilities, "listInstance");
    vi.spyOn(api.instances, "get").mockResolvedValue({
      id: "ins_1",
      name: "t3-prod-box",
      project_id: "prj_1",
      owner_id: "usr_member",
      target_id: "tgt_sb",
      state: "running",
      desired_state: "running",
      instance_class: "standard-2c4g",
      resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
      runtime_version_id: "rt_1",
      pinned: false,
      environment_id: "550e8400-e29b-41d4-a716-446655440000",
      environment_url: "https://ins_1.env.acme.test",
      environment_id_status: "confirming",
      environment_id_pending: true,
      capability_sync_revision: 12,
      capability_restart_required_at: "2026-12-20T09:00:00Z",
      model_restart_required_at: "2026-12-20T09:05:00Z",
      policy_restart_required_at: "2026-12-20T09:10:00Z",
      desired_managed_policy_digest: "abcdef1234567890desired",
      applied_managed_policy_digest: "1111112222223333applied",
      hibernate_at: "2026-12-20T12:00:00Z",
      reclaim_at: "2026-12-28T12:00:00Z",
      session_deadline: "2026-12-21T08:00:00Z",
      planned_restart_at: "2026-12-21T07:30:00Z",
      forced_restart_at: "2026-12-21T07:55:00Z",
      wake_estimate_seconds: 14,
      rebuild_warning: {
        code: "rebuild_data_not_protected",
        reason: "confirmation_required",
        snapshot_id: "snp_01abc",
        snapshot_completed_at: "2026-12-20T07:00:00Z",
        occurred_at: "2026-12-20T08:30:00Z",
      },
      sandbox: { wake: "cold", upgrade_apply: "on_rebuild" },
      created_at: "2026-10-10T08:00:00Z",
      updated_at: "2026-12-20T09:10:00Z",
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        {
          id: "tgt_sb",
          name: "sandbox-1",
          type: "sandbox",
          status: "ready",
          sandbox: {
            driver: "vercel",
            hosting: "saas",
            capabilities: {
              persistence: "pause",
              hibernate: "stop",
              egress: "tunnel",
              hosting: "saas",
              user_isolation: true,
              custom_image: true,
              max_run_seconds: 86400,
              exec: false,
            },
          },
        },
      ],
    } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.lifecyclePolicies, "getEffective").mockResolvedValue({
      values: { deletion_grace_hours: 0 },
    } as never);

    renderPage();
    expect(await screen.findByText("t3-prod-box")).toBeVisible();
    expect(screen.getByText(i18n.t("instances:hibernateColdStartNotice"))).toBeVisible();
    expect(screen.getByText(i18n.t("instances:capabilityRestartRequiredTitle"))).toBeVisible();
    expect(screen.getByText(i18n.t("instances:modelRestartRequiredTitle"))).toBeVisible();
    expect(screen.getByText(i18n.t("instances:policyRestartRequiredTitle"))).toBeVisible();
    expect(screen.getByText(i18n.t("instances:rebuildWarning.title"))).toBeVisible();
    expect(
      screen.getByRole("button", { name: i18n.t("instances:rebuildWarning.confirmFallback") }),
    ).toBeVisible();
    expect(screen.getByText("550e8400-e29b-41d4-a716-446655440000")).toBeVisible();
    expect(screen.getByText("https://ins_1.env.acme.test")).toBeVisible();
    expect(screen.getByText("abcdef1234567890…")).toBeVisible();
    expect(screen.getByText("1111112222223333…")).toBeVisible();
    expect(screen.getByText(i18n.t("instances:t3.adminMetadataNote"))).toBeVisible();
    expect(screen.getByText(i18n.t("instances:fields.hibernateAt"))).toBeVisible();
    expect(screen.getByText(i18n.t("instances:fields.forcedRestart"))).toBeVisible();
    expect(
      screen.getByText(i18n.t("instances:t3.wakeEstimateValue", { seconds: 14 })),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: i18n.t("instances:actions.snapshot.label") }),
    ).toBeDisabled();
    expect(listCapsSpy).not.toHaveBeenCalled();
  });
});
