import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { Route as InstancesRoute } from "~/routes/_app/t/$tenantSlug/instances/index";

const mocks = vi.hoisted(() => ({
  access: vi.fn(),
  tableProps: vi.fn(),
}));

vi.mock("~/features/access/guard", () => ({
  requireCan: () => () => undefined,
}));
vi.mock("~/features/shell/context", () => ({
  useCurrentTenant: () => ({ id: "tnt_acme", slug: "acme", name: "Acme", status: "active" }),
  useCurrentAccess: mocks.access,
}));
vi.mock("~/features/instances/components/InstancesTable", () => ({
  InstancesTable: (props: Record<string, unknown>) => {
    mocks.tableProps(props);
    return <div data-testid="instances-table" />;
  },
}));
vi.mock("~/features/instances/components/CreateInstanceDialog", () => ({
  CreateInstanceWorkspace: ({ initialTemplate }: { initialTemplate?: string }) => (
    <div data-testid="create-workspace" data-template={initialTemplate ?? ""}>
      open
    </div>
  ),
}));

afterEach(() => {
  cleanup();
  mocks.tableProps.mockReset();
});

function setupRoute(initialEntry = "/t/acme/instances") {
  const rootRoute = createRootRoute({ component: Outlet });
  const instancesRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/instances",
    validateSearch: InstancesRoute.options.validateSearch,
    component: InstancesRoute.options.component,
  });
  const templatesRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/config/custom-images",
    component: () => null,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([instancesRoute, templatesRoute]),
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

describe("InstancesRoute create search param sync and template shortcut", () => {
  it("opens and closes CreateInstanceWorkspace when search.create changes while mounted", async () => {
    mocks.access.mockReturnValue({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "tenant_admin",
      viaPlatform: false,
      managedProjectIds: [],
    });
    const router = setupRoute("/t/acme/instances?project=prj_1");

    expect(await screen.findByTestId("instances-table")).toBeInTheDocument();
    expect(screen.queryByTestId("create-workspace")).toBeNull();
    const browseLink = screen.getByRole("link", { name: "浏览自定义镜像" });
    expect(browseLink).toHaveAttribute("href", "/t/acme/config/custom-images?project=prj_1");
    expect(mocks.tableProps).toHaveBeenCalledWith(
      expect.objectContaining({ emptyCreateVariant: "outline" }),
    );

    await act(async () => {
      await router.navigate({
        to: "/t/$tenantSlug/instances",
        params: { tenantSlug: "acme" },
        search: { create: true, template: "cim_1" },
      });
    });
    const workspace = await screen.findByTestId("create-workspace");
    expect(workspace).toHaveTextContent("open");
    expect(workspace).toHaveAttribute("data-template", "cim_1");

    await act(async () => {
      await router.navigate({
        to: "/t/$tenantSlug/instances",
        params: { tenantSlug: "acme" },
        search: {},
      });
    });
    await waitFor(() => expect(screen.queryByTestId("create-workspace")).toBeNull());
  });

  it("hides Browse templates when user lacks custom_images.view", async () => {
    mocks.access.mockReturnValue({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "auditor",
      viaPlatform: false,
      managedProjectIds: [],
    });
    setupRoute();
    expect(await screen.findByTestId("instances-table")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "浏览自定义镜像" })).toBeNull();
  });
});
