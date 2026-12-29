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
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { InstancesTable } from "~/features/instances/components/InstancesTable";
import { i18n } from "~/i18n";
import { Profile, trackSearchRenders } from "~/test/searchRenders";

const accessMock = vi.hoisted(() =>
  vi.fn<() => TenantAccess | null>(() => ({
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  })),
);

vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: accessMock,
}));

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function renderTable(
  onFiltersChange = vi.fn(),
  props: {
    filters?: { project?: string };
    fixedProject?: string;
    onCreateInstance?: () => void;
    emptyCreateVariant?: "default" | "outline";
  } = {},
) {
  const rootRoute = createRootRoute({ component: Outlet });
  const listRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/instances",
    component: () => (
      <Profile>
        <InstancesTable
          tenant="acme"
          filters={props.filters ?? {}}
          fixedProject={props.fixedProject}
          onCreateInstance={props.onCreateInstance}
          emptyCreateVariant={props.emptyCreateVariant}
          onFiltersChange={onFiltersChange}
        />
      </Profile>
    ),
  });
  const detailRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/instances/$instanceId",
    component: () => null,
  });
  const templatesRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/config/custom-images",
    component: () => null,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([listRoute, detailRoute, templatesRoute]),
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
});

it("isolates six keystrokes from table rows", async () => {
  const checkSearchRenders = trackSearchRenders();
  vi.spyOn(api.instances, "list").mockResolvedValue({
    items: Array.from({ length: 20 }, (_, i) => ({
      id: "ins_" + i,
      name: "box-" + i,
      project_id: "p",
      owner_id: "u",
      state: "running",
      instance_class: "standard",
      resources: { cpu_millis: 2000, memory_bytes: 1024, disk_bytes: 1024 },
      runtime_version_id: "rt",
      pinned: false,
    })),
  } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
  const onFiltersChange = vi.fn();
  renderTable(onFiltersChange);
  await screen.findByText("box-0");
  vi.useFakeTimers();
  checkSearchRenders();
  fireEvent.click(screen.getByRole("checkbox", { name: i18n.t("instances:selectAll") }));
  expect(screen.getByRole("button", { name: i18n.t("common:actions.cancel") })).toBeVisible();
  expect(onFiltersChange).not.toHaveBeenCalled();
  act(() => vi.advanceTimersByTime(300));
  expect(onFiltersChange).toHaveBeenCalledExactlyOnceWith({ q: "abcdef", cursor: undefined });
  expect(screen.getByRole("textbox")).toHaveValue("abcdef");
});

it("preserves fixedProject over conflicting URL filters in empty-state Browse templates link", async () => {
  vi.spyOn(api.instances, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);

  renderTable(vi.fn(), {
    fixedProject: "prj_fixed",
    filters: { project: "prj_url_other" },
    onCreateInstance: vi.fn(),
    emptyCreateVariant: "outline",
  });

  const browse = await screen.findByRole("link", {
    name: i18n.t("instances:create.browseTemplates"),
  });
  expect(browse).toHaveAttribute("href", "/t/acme/config/custom-images?project=prj_fixed");
  const createBtn = screen.getByRole("button", { name: i18n.t("instances:create.button") });
  expect(createBtn).toHaveClass("bg-background");
});
