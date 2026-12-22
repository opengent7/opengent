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
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { InstancesTable } from "~/features/instances/components/InstancesTable";
import { i18n } from "~/i18n";

afterEach(() => vi.restoreAllMocks());

function renderTable() {
  const rootRoute = createRootRoute({ component: Outlet });
  const listRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/instances",
    component: () => <InstancesTable tenant="acme" filters={{}} onFiltersChange={vi.fn()} />,
  });
  const detailRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/instances/$instanceId",
    component: () => null,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([listRoute, detailRoute]),
    history: createMemoryHistory({ initialEntries: ["/t/acme/instances"] }),
  });
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe("InstancesTable bulk actions", () => {
  it("requires confirmation before executing bulk delete", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.instances, "list").mockResolvedValue({
      items: [
        {
          id: "ins_1",
          name: "alpha-box",
          project_id: "prj_1",
          owner_id: "usr_1",
          state: "running",
          instance_class: "standard-2c4g",
          resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
          runtime_version_id: "rt_1",
          pinned: false,
        },
        {
          id: "ins_2",
          name: "beta-box",
          project_id: "prj_1",
          owner_id: "usr_1",
          state: "running",
          instance_class: "standard-2c4g",
          resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
          runtime_version_id: "rt_1",
          pinned: false,
        },
      ],
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    const previewSpy = vi.spyOn(api.instances, "previewDelete").mockResolvedValue({
      immediate_purge_count: 1,
      grace_period_count: 0,
      recovery_protected_count: 1,
      recovery_blocked_count: 0,
      ineligible_count: 0,
      items: [],
    } as never);
    const deleteSpy = vi.spyOn(api.instances, "delete").mockResolvedValue({} as never);

    renderTable();
    await screen.findByText("alpha-box");

    await user.click(screen.getByRole("checkbox", { name: i18n.t("instances:selectAll") }));
    await user.click(screen.getByRole("button", { name: "删除" }));

    expect(deleteSpy).not.toHaveBeenCalled();
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText("批量删除 2 台实例？")).toBeVisible();
    expect(within(dialog).getByText(/默认立即彻底清除.*不可撤销/)).toBeVisible();
    expect(within(dialog).getByText(/alpha-box, beta-box/)).toBeVisible();
    await waitFor(() =>
      expect(previewSpy).toHaveBeenCalledWith({
        body: { instance_ids: ["ins_1", "ins_2"], force: false },
        headers: { "X-OpenGent-Tenant": "acme" },
        signal: expect.any(AbortSignal),
      }),
    );
    const previewAlert = await within(dialog).findByTestId("bulk-delete-preview");
    expect(previewAlert).toHaveTextContent("立即彻底清除（不可撤销）：1 台");
    expect(previewAlert).toHaveTextContent("含未完成恢复保护（转为 ≥24 小时软删）：1 台");

    await user.click(within(dialog).getByRole("button", { name: "删除（2 台）" }));
    await waitFor(() => expect(deleteSpy).toHaveBeenCalledTimes(2));
  });

  it("renders T3 environment status, restart markers, and warning badges in the list", async () => {
    vi.spyOn(api.instances, "list").mockResolvedValue({
      items: [
        {
          id: "ins_t3",
          name: "t3-sync-box",
          project_id: "prj_1",
          owner_id: "usr_1",
          state: "running",
          instance_class: "standard-2c4g",
          resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
          runtime_version_id: "rt_1",
          pinned: false,
          environment_id: "550e8400-e29b-41d4-a716-446655440000",
          environment_id_status: "outdated",
          environment_id_pending: true,
          capability_restart_required_at: "2026-12-20T09:00:00Z",
          model_restart_required_at: "2026-12-20T09:05:00Z",
          policy_restart_required_at: "2026-12-20T09:10:00Z",
          rebuild_warning: {
            code: "rebuild_data_not_protected",
            reason: "no_snapshot",
            occurred_at: "2026-12-20T09:15:00Z",
          },
        },
      ],
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);

    renderTable();
    const row = await screen.findByRole("row", { name: /t3-sync-box/ });
    expect(within(row).getByText(i18n.t("instances:t3.statuses.outdated"))).toBeVisible();
    expect(within(row).getByText(i18n.t("instances:t3.restartBadge.capability"))).toBeVisible();
    expect(within(row).getByText(i18n.t("instances:t3.restartBadge.model"))).toBeVisible();
    expect(within(row).getByText(i18n.t("instances:t3.restartBadge.policy"))).toBeVisible();
    expect(within(row).getByText(i18n.t("instances:t3.warningBadge.rebuild"))).toBeVisible();
  });
});
