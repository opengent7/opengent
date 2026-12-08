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
    const deleteSpy = vi.spyOn(api.instances, "delete").mockResolvedValue({} as never);

    renderTable();
    await screen.findByText("alpha-box");

    await user.click(screen.getByRole("checkbox", { name: i18n.t("instances:selectAll") }));
    await user.click(screen.getByRole("button", { name: "删除" }));

    expect(deleteSpy).not.toHaveBeenCalled();
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText("批量删除 2 台实例？")).toBeVisible();
    expect(within(dialog).getByText(/alpha-box, beta-box/)).toBeVisible();

    await user.click(within(dialog).getByRole("button", { name: "删除（2 台）" }));
    await waitFor(() => expect(deleteSpy).toHaveBeenCalledTimes(2));
  });
});
