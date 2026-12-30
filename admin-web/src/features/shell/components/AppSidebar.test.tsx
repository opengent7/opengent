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
import {
  AppSidebar,
  MAX_SIDEBAR_MANAGED_PROJECTS,
  selectSidebarManagedProjects,
} from "~/features/shell/components/AppSidebar";

const accessRef = vi.hoisted(() => ({ current: null as TenantAccess | null, platform: false }));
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
  useIsPlatformArea: () => accessRef.platform,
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
  accessRef.platform = false;
});

function renderSidebar(access: TenantAccess, initialPath = "/t/acme") {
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
    path: initialPath,
    component: () => (
      <SidebarProvider>
        <AppSidebar />
      </SidebarProvider>
    ),
  });
  const router = createRouter({
    routeTree: root.addChildren([page]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  return render(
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
      items: [
        { id: "cim_1", name: "img-a", pending_revisions: 4 },
        { id: "cim_2", name: "img-b", pending_revisions: 1 },
      ],
    } as never);

    renderSidebar({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "tenant_admin",
      viaPlatform: false,
      managedProjectIds: [],
    });

    const egressItem = (
      await screen.findByRole("link", { name: "出站网络（3 项待处理）" }, { timeout: 5000 })
    ).closest("[data-sidebar=menu-item]") as HTMLElement;
    expect(await within(egressItem).findByText("3")).toBeVisible();

    const agentsItem = screen
      .getByRole("link", { name: "Agent 与接入策略（2 项待处理）" })
      .closest("[data-sidebar=menu-item]") as HTMLElement;
    expect(await within(agentsItem).findByText("2")).toBeVisible();

    const imagesItem = screen
      .getByRole("link", { name: "镜像与模板（2 项待处理）" })
      .closest("[data-sidebar=menu-item]") as HTMLElement;
    expect(await within(imagesItem).findByText("2")).toBeVisible();
  });

  it("hides custom image approval badge for read-only platform super admins", async () => {
    vi.spyOn(api.egress, "listRuleRequests").mockResolvedValue({ items: [], total: 0 } as never);
    vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [], total: 0 } as never);
    vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue({
      super_admin_tenant_image_access: "read_only",
    } as never);
    vi.spyOn(api.customImages, "list").mockResolvedValue({
      items: [{ id: "cim_1", name: "img-a", pending_revisions: 2 }],
    } as never);

    renderSidebar({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: true,
      tenantRole: null,
      viaPlatform: true,
      managedProjectIds: [],
    });

    const imagesLink = await screen.findByRole("link", { name: "镜像与模板" });
    expect(imagesLink).toBeVisible();
    const imagesItem = imagesLink.closest("[data-sidebar=menu-item]") as HTMLElement;
    expect(within(imagesItem).queryByText("1")).toBeNull();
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

  it("shows API Token, Model API Key, My LLM Usage, and Change Password links in AccountNav and hides backToConsole for non-admin members", async () => {
    accessRef.current = null;
    vi.spyOn(api.branding, "getPublic").mockResolvedValue({ branding: {} } as never);
    vi.spyOn(api.me, "get").mockResolvedValue({
      user: {
        id: "usr_1",
        email: "member@acme.com",
        name: "Member",
        is_super_admin: false,
      },
      tenants: [
        {
          id: "tnt_acme",
          slug: "acme",
          name: "Acme",
          status: "active",
          role: "member",
          managed_project_ids: [],
        },
      ],
    } as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const root = createRootRoute();
    const page = createRoute({
      getParentRoute: () => root,
      path: "/account/llm-usage",
      component: () => (
        <SidebarProvider>
          <AppSidebar />
        </SidebarProvider>
      ),
    });
    const router = createRouter({
      routeTree: root.addChildren([page]),
      history: createMemoryHistory({ initialEntries: ["/account/llm-usage"] }),
    });
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    expect(await screen.findByRole("link", { name: "API 令牌" })).toBeVisible();
    expect(screen.getByRole("link", { name: "模型 API Key" })).toBeVisible();
    expect(screen.getByRole("link", { name: "我的模型用量" })).toBeVisible();
    expect(screen.getByRole("link", { name: "登录设备" })).toBeVisible();
    expect(screen.getByRole("link", { name: "修改密码" })).toBeVisible();
    expect(screen.queryByRole("link", { name: "返回控制台" })).not.toBeInTheDocument();
  });

  it("keeps platform Tenant Management linking to /platform/tenants even when signup requests are pending", async () => {
    accessRef.current = null;
    accessRef.platform = true;
    const overview = vi.spyOn(api.platform, "getOverview");
    vi.spyOn(api.platform, "listSignupRequests").mockResolvedValue({
      items: Array.from({ length: 4 }, (_, i) => ({ id: `sgr_${i}`, status: "pending_approval" })),
    } as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const root = createRootRoute();
    const page = createRoute({
      getParentRoute: () => root,
      path: "/platform",
      component: () => (
        <SidebarProvider>
          <AppSidebar />
        </SidebarProvider>
      ),
    });
    const router = createRouter({
      routeTree: root.addChildren([page]),
      history: createMemoryHistory({ initialEntries: ["/platform"] }),
    });
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const tenantMgmtLink = await screen.findByRole("link", { name: "租户（4 项待处理）" });
    expect(tenantMgmtLink).toHaveAttribute("href", "/platform/tenants");
    const item = tenantMgmtLink.closest("[data-sidebar=menu-item]") as HTMLElement;
    expect(await within(item).findByText("4")).toBeVisible();
    expect(overview).not.toHaveBeenCalled();
  });
});

describe("AppSidebar managed projects scale and boundaries", () => {
  it.each([
    { totalProjects: 0, managedCount: 0, expectedVisible: 0 },
    { totalProjects: 5, managedCount: 0, expectedVisible: 0 },
    {
      totalProjects: MAX_SIDEBAR_MANAGED_PROJECTS,
      managedCount: MAX_SIDEBAR_MANAGED_PROJECTS,
      expectedVisible: MAX_SIDEBAR_MANAGED_PROJECTS,
    },
    {
      totalProjects: MAX_SIDEBAR_MANAGED_PROJECTS + 1,
      managedCount: MAX_SIDEBAR_MANAGED_PROJECTS + 1,
      expectedVisible: MAX_SIDEBAR_MANAGED_PROJECTS,
    },
    { totalProjects: 2000, managedCount: 500, expectedVisible: MAX_SIDEBAR_MANAGED_PROJECTS },
  ])(
    "selectSidebarManagedProjects returns $expectedVisible of $managedCount managed projects ($totalProjects total)",
    ({ totalProjects, managedCount, expectedVisible }) => {
      const projects = Array.from({ length: totalProjects }, (_, i) => ({
        id: `prj_${i}`,
        name: `Project ${i}`,
      }));
      const managedIds = Array.from({ length: managedCount }, (_, i) => `prj_${i}`);
      const fromArray = selectSidebarManagedProjects(projects, managedIds);
      const fromSet = selectSidebarManagedProjects(projects, new Set(managedIds));
      expect(fromArray).toEqual(fromSet);
      expect(fromArray.visible).toHaveLength(expectedVisible);
      expect(fromArray.total).toBe(managedCount);
    },
  );

  it("keeps deep active managed project visible and never leaks unmanaged active project IDs", () => {
    const projects = Array.from({ length: 600 }, (_, i) => ({
      id: `prj_${i}`,
      name: `Project ${i}`,
    }));
    const managedIds = Array.from({ length: 500 }, (_, i) => `prj_${i}`);

    const withManagedActive = selectSidebarManagedProjects(projects, managedIds, "prj_450");
    expect(withManagedActive.visible).toHaveLength(MAX_SIDEBAR_MANAGED_PROJECTS);
    expect(withManagedActive.total).toBe(500);
    expect(withManagedActive.visible.some((p) => p.id === "prj_450")).toBe(true);

    const withUnmanagedActive = selectSidebarManagedProjects(projects, managedIds, "prj_550");
    expect(withUnmanagedActive.visible).toHaveLength(MAX_SIDEBAR_MANAGED_PROJECTS);
    expect(withUnmanagedActive.visible.some((p) => p.id === "prj_550")).toBe(false);
  });

  it.each([
    { label: "limit=0", limit: 0, expectedVisible: 0 },
    { label: "limit=-2", limit: -2, expectedVisible: 0 },
    { label: "limit=-Infinity", limit: Number.NEGATIVE_INFINITY, expectedVisible: 0 },
    { label: "limit=0.8", limit: 0.8, expectedVisible: 0 },
    {
      label: "limit=NaN (fallback)",
      limit: Number.NaN,
      expectedVisible: MAX_SIDEBAR_MANAGED_PROJECTS,
    },
    {
      label: "limit=undefined (fallback)",
      limit: undefined,
      expectedVisible: MAX_SIDEBAR_MANAGED_PROJECTS,
    },
    { label: "limit=Infinity (uncapped)", limit: Number.POSITIVE_INFINITY, expectedVisible: 20 },
  ])(
    "respects $label in selectSidebarManagedProjects without leaking active project on zero cap",
    ({ limit, expectedVisible }) => {
      const projects = Array.from({ length: 25 }, (_, i) => ({
        id: `prj_${i}`,
        name: `Project ${i}`,
      }));
      const managedIds = Array.from({ length: 20 }, (_, i) => `prj_${i}`);
      const res = selectSidebarManagedProjects(projects, managedIds, "prj_19", limit);
      expect(res.visible).toHaveLength(expectedVisible);
      expect(res.total).toBe(20);
    },
  );

  it("renders exact cap without overflow link at 12 projects and shows All projects link at 13", async () => {
    const twelve = Array.from({ length: MAX_SIDEBAR_MANAGED_PROJECTS }, (_, i) => ({
      id: `prj_${i}`,
      name: `Project ${i}`,
    }));
    const listProjects = vi
      .spyOn(api.projects, "list")
      .mockResolvedValue({ items: twelve } as never);

    const first = renderSidebar({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "member",
      viaPlatform: false,
      managedProjectIds: twelve.map((p) => p.id),
    });

    const subList12 = await screen.findByRole("list", { name: "我管理的项目" });
    expect(within(subList12).getAllByRole("link")).toHaveLength(MAX_SIDEBAR_MANAGED_PROJECTS);
    expect(within(subList12).queryByRole("link", { name: /全部项目/ })).toBeNull();
    first.unmount();

    const thirteen = [...twelve, { id: "prj_12", name: "Project 12" }];
    listProjects.mockResolvedValue({ items: thirteen } as never);
    renderSidebar({
      tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "member",
      viaPlatform: false,
      managedProjectIds: thirteen.map((p) => p.id),
    });

    const subList13 = await screen.findByRole("list", { name: "我管理的项目" });
    expect(within(subList13).getAllByRole("link")).toHaveLength(MAX_SIDEBAR_MANAGED_PROJECTS + 1);
    const allLink = within(subList13).getByRole("link", { name: "全部项目（13）" });
    expect(allLink).toHaveAttribute("href", "/t/acme/projects");
  });

  it("caps 500 managed projects in the sidebar while keeping the active deep project highlighted", async () => {
    const projects = Array.from({ length: 1000 }, (_, i) => ({
      id: `prj_${i}`,
      name: `Project ${i}`,
    }));
    const managedIds = Array.from({ length: 500 }, (_, i) => `prj_${i}`);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: projects } as never);

    renderSidebar(
      {
        tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
        isSuperAdmin: false,
        tenantRole: "member",
        viaPlatform: false,
        managedProjectIds: managedIds,
      },
      "/t/acme/projects/prj_420",
    );

    const subList = await screen.findByRole("list", { name: "我管理的项目" });
    expect(within(subList).getAllByRole("link")).toHaveLength(MAX_SIDEBAR_MANAGED_PROJECTS + 1);
    const activeLink = within(subList).getByRole("link", { name: "Project 420" });
    expect(activeLink).toHaveAttribute("data-active", "");
    expect(within(subList).getByRole("link", { name: "Project 0" })).not.toHaveAttribute(
      "data-active",
    );
    expect(within(subList).getByRole("link", { name: "全部项目（500）" })).toHaveAttribute(
      "href",
      "/t/acme/projects",
    );
  });
});
