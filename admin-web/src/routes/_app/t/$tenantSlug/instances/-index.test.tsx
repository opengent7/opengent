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

vi.mock("~/features/access/guard", () => ({
  requireCan: () => () => undefined,
}));
vi.mock("~/features/shell/context", () => ({
  useCurrentTenant: () => ({ id: "tnt_acme", slug: "acme", name: "Acme", status: "active" }),
}));
vi.mock("~/features/instances/components/InstancesTable", () => ({
  InstancesTable: () => <div data-testid="instances-table" />,
}));
vi.mock("~/features/instances/components/CreateInstanceDialog", () => ({
  CreateInstanceWorkspace: ({ initialTemplate }: { initialTemplate?: string }) => (
    <div data-testid="create-workspace" data-template={initialTemplate ?? ""}>
      open
    </div>
  ),
}));

afterEach(cleanup);

describe("InstancesRoute create search param sync", () => {
  it("opens and closes CreateInstanceWorkspace when search.create changes while mounted", async () => {
    const rootRoute = createRootRoute({ component: Outlet });
    const instancesRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: "/t/$tenantSlug/instances",
      validateSearch: InstancesRoute.options.validateSearch,
      component: InstancesRoute.options.component,
    });
    const router = createRouter({
      routeTree: rootRoute.addChildren([instancesRoute]),
      history: createMemoryHistory({ initialEntries: ["/t/acme/instances"] }),
    });
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    expect(await screen.findByTestId("instances-table")).toBeInTheDocument();
    expect(screen.queryByTestId("create-workspace")).toBeNull();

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
});
