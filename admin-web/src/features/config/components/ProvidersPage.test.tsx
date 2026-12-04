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
import { ProvidersPage } from "~/features/config/components/ProvidersPage";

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

const OPENAI_PROVIDER: components["schemas"]["ModelProvider"] = {
  id: "mpr_openai",
  type: "openai",
  name: "OpenAI 1",
  base_url: "https://api.openai.com/v1",
  models: [{ slug: "gpt-6" }],
  secret_id: "sec_1",
  api_key_last4: "1234",
  allowed_project_ids: [],
  credential_mode: "substitute",
  created_at: "2026-12-04T08:00:00Z",
  updated_at: "2026-12-04T08:00:00Z",
};

afterEach(() => {
  vi.restoreAllMocks();
  accessRef.current = null;
});

function renderPage(opts: {
  instanceModelGateway?: boolean;
  providers?: components["schemas"]["ModelProvider"][];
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
    created_at: "2026-12-04T08:00:00Z",
  } as components["schemas"]["Tenant"]);
  vi.spyOn(api.modelProviders, "list").mockResolvedValue({ items: opts.providers ?? [] });
  vi.spyOn(api.modelProviders, "getSettings").mockResolvedValue({
    auto_test: false,
    auto_test_interval_minutes: 60,
  });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/model-providers",
    component: () => <ProvidersPage tenant="acme" tab="providers" />,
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
  const router = createRouter({
    routeTree: root.addChildren([page, gateway, routeGroups]),
    history: createMemoryHistory({ initialEntries: ["/t/acme/config/model-providers"] }),
  });
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe("config/ProvidersPage legacy notices", () => {
  it("shows the default Magpie gateway banner with navigation links when gateway is on", async () => {
    renderPage({});
    expect(await screen.findByText("当前租户默认使用内置模型网关（Magpie）")).toBeVisible();
    expect(screen.getByRole("button", { name: "前往模型网关" })).toHaveAttribute(
      "href",
      "/t/acme/config/model-gateway",
    );
    expect(screen.getByRole("button", { name: "查看模型路由组" })).toHaveAttribute(
      "href",
      "/t/acme/config/route-groups",
    );
  });

  it("shows the single-connection limit hint when gateway is off and a provider exists", async () => {
    renderPage({ instanceModelGateway: false, providers: [OPENAI_PROVIDER] });
    expect(await screen.findByText("单连接兼容模式每种协议最多配置 1 个供应商")).toBeVisible();
    expect(screen.getByRole("button", { name: "前往模型网关" })).toHaveAttribute(
      "href",
      "/t/acme/config/model-gateway",
    );
  });
});
