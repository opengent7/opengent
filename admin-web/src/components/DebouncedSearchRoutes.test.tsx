import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { i18n } from "~/i18n";
import { Route as Tenants } from "~/routes/_app/platform/tenants";
import { Route as Instances } from "~/routes/_app/t/$tenantSlug/instances/index";

vi.mock("~/features/instances/components/CreateInstanceDialog", () => ({
  CreateInstanceDialog: () => null,
  CreateInstanceWorkspace: () => null,
}));

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it.each([
  {
    path: "/platform/tenants",
    filter: "status=active",
    reset: "common:actions.resetFilters",
    route: Tenants,
  },
  {
    path: "/t/acme/instances",
    filter: "owner=alice",
    reset: "instances:filters.clear",
    route: Instances,
  },
] as const)(
  "keeps $filter cleared when retyping during a pending reset on $path",
  async ({ path, filter, reset, route }) => {
    vi.spyOn(window, "scrollTo").mockImplementation(() => {});
    let release!: () => void;
    const pending = new Promise<void>((resolve) => {
      release = resolve;
    });
    const root = createRootRoute();
    const page = createRoute({
      getParentRoute: () => root,
      path: route === Instances ? "/t/$tenantSlug/instances" : "/platform/tenants",
      validateSearch: route.options.validateSearch,
      loaderDeps: route.options.loaderDeps as never,
      component: route.options.component,
      beforeLoad: ({ location }) => (location.searchStr === "" ? pending : undefined),
    });
    const history = createMemoryHistory({ initialEntries: [path + "?q=alpha&" + filter] });
    const router = createRouter({ routeTree: root.addChildren([page]), history });
    const client = new QueryClient({
      defaultOptions: { queries: { enabled: false, retry: false } },
    });
    await router.load();
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );
    const input = await screen.findByDisplayValue("alpha", {}, { timeout: 5000 });
    vi.useFakeTimers();
    await act(async () => {
      fireEvent.click(screen.getAllByRole("button", { name: i18n.t(reset) })[0]!);
    });
    expect(router.state.status).toBe("pending");
    expect(input).toHaveValue("");
    expect(history.location.search).toBe("");
    fireEvent.change(input, { target: { value: "alpha" } });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
    });
    await act(async () => {
      release();
    });
    expect(history.location.search).toBe("?q=alpha");
    expect(router.state.location.searchStr).toBe("?q=alpha");
    expect(input).toHaveValue("alpha");
  },
);
