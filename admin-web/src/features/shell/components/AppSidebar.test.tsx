import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen, within } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SidebarProvider } from "~/components/ui/sidebar";
import type { TenantAccess } from "~/features/access/permissions";
import { AppSidebar } from "~/features/shell/components/AppSidebar";

const accessRef = vi.hoisted(() => ({ current: null as TenantAccess | null }));
vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useCurrentAccess: () => accessRef.current,
  useCurrentTenant: () => ({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    branding: {},
    security_policy: { instance_model_gateway: true },
  }),
  useIsPlatformArea: () => false,
}));

beforeAll(() => {
  Object.defineProperty(window, "matchMedia", {
    writable: true,
    value: vi.fn().mockImplementation((query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: vi.fn(),
    })),
  });
});

afterEach(() => {
  vi.restoreAllMocks();
  accessRef.current = null;
});

function renderSidebar(access: TenantAccess) {
  accessRef.current = access;
  vi.spyOn(api.branding, "getPublic").mockResolvedValue({ branding: {} } as never);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    branding: {},
    security_policy: { instance_model_gateway: true },
  } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/t/acme",
    component: () => (
      <SidebarProvider>
        <AppSidebar />
      </SidebarProvider>
    ),
  });
  const router = createRouter({
    routeTree: root.addChildren([page]),
    history: createMemoryHistory({ initialEntries: ["/t/acme"] }),
  });
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe("AppSidebar pending badges", () => {
  it("shows pending count badges on egress, agents, and image templates for tenant admins", async () => {
    vi.spyOn(api.egress, "listRuleRequests").mockResolvedValue({ items: [], total: 3 } as never);
    vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [], total: 2 } as never);
    vi.spyOn(api.customImages, "list").mockResolvedValue({
      items: [{ id: "cim_1", name: "img", pending_revisions: 4 }],
    } as never);

    renderSidebar({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "tenant_admin",
      viaPlatform: false,
      managedProjectIds: [],
    });

    const egressItem = (await screen.findByRole("link", { name: "网络出站策略" })).closest(
      "[data-sidebar=menu-item]",
    ) as HTMLElement;
    expect(await within(egressItem).findByText("3")).toBeVisible();

    const agentsItem = screen
      .getByRole("link", { name: "Agent 与接入策略" })
      .closest("[data-sidebar=menu-item]") as HTMLElement;
    expect(await within(agentsItem).findByText("2")).toBeVisible();

    const imagesItem = screen
      .getByRole("link", { name: "镜像与模板" })
      .closest("[data-sidebar=menu-item]") as HTMLElement;
    expect(await within(imagesItem).findByText("4")).toBeVisible();
  });

  it("does not query pending approval queues for project admins lacking tenant approval permissions", async () => {
    const egress = vi.spyOn(api.egress, "listRuleRequests");
    const providers = vi.spyOn(api.providers, "listRequests");
    const images = vi.spyOn(api.customImages, "list");
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Web" }],
    } as never);

    renderSidebar({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "member",
      viaPlatform: false,
      managedProjectIds: ["prj_1"],
    });

    expect(await screen.findByRole("link", { name: "项目" })).toBeVisible();
    expect(egress).not.toHaveBeenCalled();
    expect(providers).not.toHaveBeenCalled();
    expect(images).not.toHaveBeenCalled();
  });
});
