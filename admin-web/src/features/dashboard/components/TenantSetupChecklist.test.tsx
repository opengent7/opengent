import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { TenantSetupChecklist } from "~/features/dashboard/components/TenantSetupChecklist";

const accessRef = vi.hoisted(() => ({ current: null as TenantAccess | null }));
vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useCurrentAccess: () => accessRef.current,
}));

const tenantAdminAccess: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const TARGET = {
  id: "tgt_1",
  name: "main",
  type: "docker",
  access_mode: "agent",
  visibility: "tenant",
  project_ids: [],
  min_sandbox_level: "standard",
  pool: false,
  labels: {},
  status: "ready",
  nodes_total: 1,
  nodes_ready: 1,
  created_at: "2026-12-01T08:00:00Z",
} as components["schemas"]["Target"];

afterEach(() => {
  vi.restoreAllMocks();
  accessRef.current = null;
});

function renderChecklist(opts: {
  instanceModelGateway?: boolean;
  legacyProviders?: number;
  gatewayProviders?: number;
  publishedRouteGroups?: number;
  instanceCount?: number;
  projectsPage?: {
    items: Array<{ id: string; status: string; member_count: number }>;
    next_page_token?: string;
  };
}) {
  accessRef.current = tenantAdminAccess;
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    plan_id: "pln_default",
    default_locale: "zh-CN",
    default_timezone: "UTC",
    quota_overrides: {},
    quotas: {},
    branding: {},
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      ...(opts.instanceModelGateway === undefined
        ? {}
        : { instance_model_gateway: opts.instanceModelGateway }),
    },
    created_at: "2026-12-01T08:00:00Z",
  } as components["schemas"]["Tenant"]);
  vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
    items: [{ id: "cls_1", allowed_target_types: ["docker"] }],
  } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue(
    (opts.projectsPage ?? {
      items: [{ id: "prj_1", status: "active", member_count: 1 }],
    }) as never,
  );
  vi.spyOn(api.modelProviders, "list").mockResolvedValue({
    items: Array.from({ length: opts.legacyProviders ?? 0 }, (_, i) => ({ id: `mpr_${i}` })),
  } as never);
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
    items: Array.from({ length: opts.gatewayProviders ?? 0 }, (_, i) => ({
      id: `mgw_${i}`,
      status: "active",
    })),
  } as never);
  vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
    items: Array.from({ length: opts.publishedRouteGroups ?? 0 }, (_, i) => ({
      id: `mrg_${i}`,
      status: "published",
    })),
  } as never);

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => (
      <TenantSetupChecklist tenant="acme" targets={[TARGET]} instanceCount={opts.instanceCount} />
    ),
  });
  const instances = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/instances",
    component: () => <div>instances</div>,
  });
  const users = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/users",
    component: () => <div>users</div>,
  });
  const gateway = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/model-gateway",
    component: () => <div>gateway</div>,
  });
  const routeGroups = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/route-groups",
    component: () => <div>route-groups</div>,
  });
  const providers = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/model-providers",
    component: () => <div>providers</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([page, instances, users, gateway, routeGroups, providers]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe("TenantSetupChecklist", () => {
  it("guides to Model Gateway by default and requires a published route group even if legacy providers exist", async () => {
    renderChecklist({ legacyProviders: 1, gatewayProviders: 0, publishedRouteGroups: 0 });
    expect(await screen.findByText("在模型网关中添加供应商并发布路由组")).toBeVisible();
    expect(screen.getByRole("link", { name: "前往供应商" })).toHaveAttribute(
      "href",
      "/t/acme/config/model-gateway",
    );
  });

  it("guides to route groups when a gateway provider exists but no route group is published", async () => {
    renderChecklist({ gatewayProviders: 1, publishedRouteGroups: 0 });
    expect(await screen.findByText("发布至少一个模型路由组")).toBeVisible();
    expect(screen.getByRole("link", { name: "前往路由组" })).toHaveAttribute(
      "href",
      "/t/acme/config/route-groups",
    );
  });

  it("hides once a gateway route group is published", async () => {
    renderChecklist({ legacyProviders: 0, publishedRouteGroups: 1 });
    await vi.waitFor(() => expect(api.modelRouteGroups.list).toHaveBeenCalled());
    expect(screen.queryByText("租户环境就绪检查")).toBeNull();
  });

  it("uses legacy model providers when instance_model_gateway is explicitly false", async () => {
    renderChecklist({ instanceModelGateway: false, legacyProviders: 0, publishedRouteGroups: 0 });
    expect(await screen.findByText("配置模型供应商或发布模型路由组")).toBeVisible();
    expect(screen.getByRole("link", { name: "前往模型配置" })).toHaveAttribute(
      "href",
      "/t/acme/config/model-providers",
    );
  });

  it("guides to launching the first instance and inviting members when instanceCount is 0", async () => {
    renderChecklist({ publishedRouteGroups: 1, instanceCount: 0 });
    expect(await screen.findByText("启动首个开发实例")).toBeVisible();
    expect(screen.getByRole("link", { name: "前往实例" })).toHaveAttribute(
      "href",
      "/t/acme/instances",
    );
    expect(screen.getByRole("link", { name: "邀请成员" })).toHaveAttribute("href", "/t/acme/users");
    expect(api.modelProviders.list).not.toHaveBeenCalled();
  });

  it("skips all setup queries when instanceCount is already greater than 0", async () => {
    renderChecklist({ publishedRouteGroups: 0, instanceCount: 3 });
    await Promise.resolve();
    expect(screen.queryByText("租户环境就绪检查")).toBeNull();
    expect(api.instanceClasses.list).not.toHaveBeenCalled();
    expect(api.projects.list).not.toHaveBeenCalled();
    expect(api.modelProviders.list).not.toHaveBeenCalled();
    expect(api.modelGateway.listProviders).not.toHaveBeenCalled();
    expect(api.modelRouteGroups.list).not.toHaveBeenCalled();
  });

  it("renders the checklist with the project step incomplete when the probe returns false", async () => {
    renderChecklist({
      publishedRouteGroups: 1,
      projectsPage: { items: [{ id: "prj_empty", status: "active", member_count: 0 }] },
    });
    expect(await screen.findByText("至少一个活跃项目已添加成员")).toBeVisible();
    expect(screen.getByRole("link", { name: "前往项目" })).toHaveAttribute(
      "href",
      "/t/acme/projects",
    );
    expect(api.projects.list).toHaveBeenCalledTimes(1);
    expect(api.projects.list).toHaveBeenCalledWith(
      expect.objectContaining({
        query: { page_size: 20 },
        headers: { "X-OpenGent-Tenant": "acme" },
      }),
    );
  });

  it("stops probing projects after page 1 when an active project with members is found", async () => {
    renderChecklist({
      publishedRouteGroups: 0,
      projectsPage: {
        items: [{ id: "prj_1", status: "active", member_count: 2 }],
        next_page_token: "tok_2",
      },
    });
    expect(await screen.findByText("在模型网关中添加供应商并发布路由组")).toBeVisible();
    expect(api.projects.list).toHaveBeenCalledTimes(1);
    expect(api.projects.list).toHaveBeenCalledWith(
      expect.objectContaining({
        query: { page_size: 20 },
        headers: { "X-OpenGent-Tenant": "acme" },
      }),
    );
  });
});
