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
import { useEffect, useState } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as dataTableMod from "~/components/DataTable";
import type { TenantAccess } from "~/features/access/permissions";
import * as actionsMenuMod from "~/features/instances/components/InstanceActionsMenu";
import {
  createSelectionStore,
  InstancesTable,
} from "~/features/instances/components/InstancesTable";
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
    expect(within(dialog).getByText(/默认立即删除.*不可撤销/)).toBeVisible();
    expect(within(dialog).getByText(/alpha-box, beta-box/)).toBeVisible();
    await waitFor(() =>
      expect(previewSpy).toHaveBeenCalledWith({
        body: { instance_ids: ["ins_1", "ins_2"], force: false },
        headers: { "X-OpenGent-Tenant": "acme" },
        signal: expect.any(AbortSignal),
      }),
    );
    const previewAlert = await within(dialog).findByTestId("bulk-delete-preview");
    expect(previewAlert).toHaveTextContent("立即永久删除，不可撤销：1 台");
    expect(previewAlert).toHaveTextContent("数据恢复未完成，至少保留 24 小时：1 台");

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

describe("createSelectionStore state transitions", () => {
  it.each([
    {
      name: "single toggle on and off",
      rows: ["a", "b"],
      run: (s: ReturnType<typeof createSelectionStore>) => {
        s.toggle("a");
        const mid = {
          a: s.isSelected("a"),
          state: s.getCheckState(),
          size: s.getSelectedIds().size,
        };
        s.toggle("a");
        return {
          mid,
          end: { a: s.isSelected("a"), state: s.getCheckState(), size: s.getSelectedIds().size },
        };
      },
      expected: {
        mid: { a: true, state: "some", size: 1 },
        end: { a: false, state: "none", size: 0 },
      },
    },
    {
      name: "select-all then deselect-all",
      rows: ["a", "b", "c"],
      run: (s: ReturnType<typeof createSelectionStore>) => {
        s.toggleAll(true);
        const mid = { state: s.getCheckState(), ids: [...s.getSelectedIds()] };
        s.toggleAll(false);
        return { mid, end: { state: s.getCheckState(), ids: [...s.getSelectedIds()] } };
      },
      expected: {
        mid: { state: "all", ids: ["a", "b", "c"] },
        end: { state: "none", ids: [] },
      },
    },
    {
      name: "indeterminate state promotes to all on toggleAll and ignores unknown IDs",
      rows: ["a", "b"],
      run: (s: ReturnType<typeof createSelectionStore>) => {
        s.toggle("unknown", true);
        s.toggle("a", true);
        const mid = { state: s.getCheckState(), ids: [...s.getSelectedIds()] };
        s.toggleAll();
        return { mid, end: { state: s.getCheckState(), ids: [...s.getSelectedIds()] } };
      },
      expected: {
        mid: { state: "some", ids: ["a"] },
        end: { state: "all", ids: ["a", "b"] },
      },
    },
    {
      name: "prunes stale IDs when rows change",
      rows: ["a", "b", "c"],
      run: (s: ReturnType<typeof createSelectionStore>) => {
        s.toggle("a", true);
        s.toggle("b", true);
        s.syncRows(["b", "d"]);
        return { state: s.getCheckState(), ids: [...s.getSelectedIds()], a: s.isSelected("a") };
      },
      expected: { state: "some", ids: ["b"], a: false },
    },
    {
      name: "demotes all -> some when a new row arrives and promotes some -> all when unselected row disappears",
      rows: ["a", "b"],
      run: (s: ReturnType<typeof createSelectionStore>) => {
        s.toggleAll(true);
        s.syncRows(["a", "b", "c"]);
        const afterAdd = s.getCheckState();
        s.syncRows(["a", "b"]);
        const afterRemove = s.getCheckState();
        return { afterAdd, afterRemove };
      },
      expected: { afterAdd: "some", afterRemove: "all" },
    },
    {
      name: "handles empty rows and clear cleanly",
      rows: [],
      run: (s: ReturnType<typeof createSelectionStore>) => {
        s.toggleAll(true);
        const emptyState = { state: s.getCheckState(), size: s.getSelectedIds().size };
        s.syncRows(["a"]);
        s.toggle("a", true);
        s.clear();
        const afterClear = { state: s.getCheckState(), size: s.getSelectedIds().size };
        s.toggle("a", true);
        s.syncRows([]);
        const afterEmptySync = { state: s.getCheckState(), size: s.getSelectedIds().size };
        return { emptyState, afterClear, afterEmptySync };
      },
      expected: {
        emptyState: { state: "none", size: 0 },
        afterClear: { state: "none", size: 0 },
        afterEmptySync: { state: "none", size: 0 },
      },
    },
  ])("$name", ({ rows, run, expected }) => {
    const store = createSelectionStore();
    store.syncRows(rows);
    expect(run(store)).toEqual(expected);
  });

  it("cleans up listeners on unsubscribe and skips redundant notifications", () => {
    const store = createSelectionStore();
    store.syncRows(["a", "b"]);
    const listener = vi.fn();
    const unsub = store.subscribe(listener);
    expect(store.getListenerCount()).toBe(1);

    store.clear();
    store.toggle("a", false);
    expect(listener).not.toHaveBeenCalled();

    store.toggle("a", true);
    store.toggle("a", true);
    expect(listener).toHaveBeenCalledTimes(1);

    unsub();
    expect(store.getListenerCount()).toBe(0);
    store.toggleAll(true);
    expect(listener).toHaveBeenCalledTimes(1);
  });
});

describe("InstancesTable selection isolation and lifecycle", () => {
  const makeInstance = (i: number) => ({
    id: `ins_${i}`,
    name: `box-${i}`,
    project_id: "prj_1",
    owner_id: "usr_1",
    state: "running",
    instance_class: "standard-2c4g",
    resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
    runtime_version_id: "rt_1",
    pinned: false,
  });

  it("triggers zero DataTable and zero InstanceActionsMenu re-renders when toggling checkboxes", async () => {
    const dataTableSpy = vi.spyOn(dataTableMod, "DataTable");
    const menuSpy = vi.spyOn(actionsMenuMod, "InstanceActionsMenu");
    vi.spyOn(api.instances, "list").mockResolvedValue({
      items: Array.from({ length: 10 }, (_, i) => makeInstance(i)),
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);

    renderTable();
    await screen.findByText("box-0");
    expect(dataTableSpy).toHaveBeenCalled();
    expect(menuSpy).toHaveBeenCalled();

    dataTableSpy.mockClear();
    menuSpy.mockClear();

    const row0 = screen.getByRole("checkbox", {
      name: i18n.t("instances:select", { name: "box-0" }),
    });
    const row1 = screen.getByRole("checkbox", {
      name: i18n.t("instances:select", { name: "box-1" }),
    });
    const selectAll = screen.getByRole("checkbox", { name: i18n.t("instances:selectAll") });

    fireEvent.click(row0);
    expect(row0).toHaveAttribute("aria-checked", "true");
    expect(selectAll).toHaveAttribute("aria-checked", "mixed");

    fireEvent.click(row1);
    expect(row1).toHaveAttribute("aria-checked", "true");

    fireEvent.click(selectAll);
    expect(selectAll).toHaveAttribute("aria-checked", "true");

    fireEvent.click(selectAll);
    expect(selectAll).toHaveAttribute("aria-checked", "false");

    expect(dataTableSpy).toHaveBeenCalledTimes(0);
    expect(menuSpy).toHaveBeenCalledTimes(0);
  });

  it("clears selection on tenant, page, or filter change and prunes stale IDs when rows update", async () => {
    let currentItems = [makeInstance(0), makeInstance(1)];
    vi.spyOn(api.instances, "list").mockImplementation(
      async () => ({ items: currentItems }) as never,
    );
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);

    const setterHolder: {
      current:
        | ((next: { tenant: string; filters: { cursor?: string; q?: string } }) => void)
        | null;
    } = { current: null };
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    function Wrapper() {
      const [props, setProps] = useState<{
        tenant: string;
        filters: { cursor?: string; q?: string };
      }>({ tenant: "acme", filters: {} });
      useEffect(() => {
        setterHolder.current = setProps;
      }, [setProps]);
      return (
        <InstancesTable tenant={props.tenant} filters={props.filters} onFiltersChange={vi.fn()} />
      );
    }

    const rootRoute = createRootRoute({ component: Outlet });
    const listRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: "/t/$tenantSlug/instances",
      component: Wrapper,
    });
    const router = createRouter({
      routeTree: rootRoute.addChildren([listRoute]),
      history: createMemoryHistory({ initialEntries: ["/t/acme/instances"] }),
    });
    const view = render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    await screen.findByText("box-0");
    fireEvent.click(
      screen.getByRole("checkbox", { name: i18n.t("instances:select", { name: "box-0" }) }),
    );
    expect(screen.getByText(i18n.t("instances:selected", { count: 1 }))).toBeVisible();

    currentItems = [makeInstance(1)];
    await act(async () => {
      await qc.invalidateQueries();
    });
    await waitFor(() => expect(screen.queryByText("box-0")).toBeNull());
    expect(screen.queryByText(i18n.t("instances:selected", { count: 1 }))).toBeNull();

    fireEvent.click(
      screen.getByRole("checkbox", { name: i18n.t("instances:select", { name: "box-1" }) }),
    );
    expect(screen.getByText(i18n.t("instances:selected", { count: 1 }))).toBeVisible();

    act(() => setterHolder.current?.({ tenant: "acme", filters: { cursor: "page2" } }));
    await waitFor(() =>
      expect(screen.queryByText(i18n.t("instances:selected", { count: 1 }))).toBeNull(),
    );

    fireEvent.click(
      screen.getByRole("checkbox", { name: i18n.t("instances:select", { name: "box-1" }) }),
    );
    expect(screen.getByText(i18n.t("instances:selected", { count: 1 }))).toBeVisible();

    act(() => setterHolder.current?.({ tenant: "beta", filters: {} }));
    await waitFor(() =>
      expect(screen.queryByText(i18n.t("instances:selected", { count: 1 }))).toBeNull(),
    );

    view.unmount();
  });

  it("skips listing tenant projects when fixedProject is set and lifts row dropdown menus with keyboard and Escape focus restoration", async () => {
    const listProjectsSpy = vi
      .spyOn(api.projects, "list")
      .mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.instances, "list").mockResolvedValue({
      items: [makeInstance(0), makeInstance(1)],
    } as never);

    const user = userEvent.setup();
    renderTable(vi.fn(), { fixedProject: "prj_fixed" });

    expect(await screen.findByText("box-0")).toBeVisible();
    expect(listProjectsSpy).not.toHaveBeenCalled();
    expect(document.querySelectorAll('tbody [data-slot="dropdown-menu-trigger"]')).toHaveLength(0);

    const triggerLabel = i18n.t("instances:actionsFor", { name: "box-0" });
    const trigger = screen.getByRole("button", { name: triggerLabel });
    trigger.focus();
    await user.keyboard("{ArrowDown}");
    expect(await screen.findByRole("menu")).toBeVisible();
    expect(document.querySelectorAll('tbody [data-slot="dropdown-menu-trigger"]')).toHaveLength(1);

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    await waitFor(() =>
      expect(document.activeElement).toBe(screen.getByRole("button", { name: triggerLabel })),
    );
  });
});
