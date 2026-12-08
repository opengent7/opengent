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
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { PluginsDrawerButton } from "~/features/model-gateway/components/PluginsDrawer";
import { RouteGroupsPage } from "~/features/model-gateway/components/RouteGroupsPage";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

const accessRef = vi.hoisted(() => ({ current: null as TenantAccess | null }));
vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useCurrentAccess: () => accessRef.current,
}));

const ADMIN: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

beforeEach(() => {
  accessRef.current = ADMIN;
});

afterEach(() => {
  vi.restoreAllMocks();
  accessRef.current = null;
});

describe("PluginsDrawerButton controlled drawer state", () => {
  it("opens when controlled open=true (drawer=plugins) and notifies onOpenChange(false) when closed", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGatewayPlugins, "list").mockResolvedValue({ items: [] } as never);
    const onOpenChange = vi.fn();

    renderWithQueryClient(<PluginsDrawerButton tenant="acme" open onOpenChange={onOpenChange} />);

    expect(await screen.findByText(i18n.t("modelGateway:pluginCatalog.empty.title"))).toBeVisible();
    await user.keyboard("{Escape}");
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("opens GatewaySettingsButton when controlled open=true (drawer=settings) and notifies onOpenChange(false)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
    } as never);
    const onOpenChange = vi.fn();

    renderWithQueryClient(<GatewaySettingsButton tenant="acme" open onOpenChange={onOpenChange} />);

    expect(
      await screen.findByRole("dialog", { name: i18n.t("modelGateway:gatewaySettings.title") }),
    ).toBeVisible();
    await user.keyboard("{Escape}");
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });
});

describe("RouteGroupsPage view tabs", () => {
  it("switches between route groups and live health diagnostics and toggles the requests shortcut", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
    } as never);
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.modelRouteGroups, "listHealth").mockResolvedValue({
      summary: { total: 0, healthy: 0, degraded: 0, cooling: 0, offline: 0 },
      groups: [],
    } as never);
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);

    const onViewChange = vi.fn();
    let currentView: "groups" | "health" = "groups";
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const root = createRootRoute();
    const page = createRoute({
      getParentRoute: () => root,
      path: "/t/$tenantSlug/config/route-groups",
      component: () => (
        <RouteGroupsPage tenant="acme" view={currentView} onViewChange={onViewChange} />
      ),
    });
    const usage = createRoute({
      getParentRoute: () => root,
      path: "/t/$tenantSlug/usage",
      component: () => <div>usage</div>,
    });
    const router = createRouter({
      routeTree: root.addChildren([page, usage]),
      history: createMemoryHistory({ initialEntries: ["/t/acme/config/route-groups"] }),
    });

    const { unmount } = render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const healthTab = await screen.findByRole("tab", {
      name: i18n.t("modelGateway:gatewaySettings.routeViews.health"),
    });
    expect(screen.queryByText(i18n.t("modelGateway:healthOverview.openRequests"))).toBeNull();

    await user.click(healthTab);
    expect(onViewChange).toHaveBeenCalledWith("health");
    unmount();

    currentView = "health";
    const healthRouter = createRouter({
      routeTree: root.addChildren([page, usage]),
      history: createMemoryHistory({ initialEntries: ["/t/acme/config/route-groups"] }),
    });
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={healthRouter} />
      </QueryClientProvider>,
    );
    expect(
      await screen.findByText(i18n.t("modelGateway:healthOverview.openRequests")),
    ).toBeVisible();
  });
});
