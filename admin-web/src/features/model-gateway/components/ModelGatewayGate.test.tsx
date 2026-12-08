import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { can, type TenantAccess } from "~/features/access/permissions";
import { RouteGroupsPage } from "~/features/model-gateway/components/RouteGroupsPage";
import { TENANT_NAV } from "~/features/shell/nav";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

afterEach(() => vi.restoreAllMocks());

const tenant = { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" as const };
const ACCESS: Record<string, TenantAccess> = {
  tenantAdmin: {
    tenant,
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  },
  superAdmin: {
    tenant,
    isSuperAdmin: true,
    tenantRole: null,
    viaPlatform: true,
    managedProjectIds: [],
  },
  projectAdmin: {
    tenant,
    isSuperAdmin: false,
    tenantRole: "member",
    viaPlatform: false,
    managedProjectIds: ["prj_1"],
  },
  auditor: {
    tenant,
    isSuperAdmin: false,
    tenantRole: "auditor",
    viaPlatform: false,
    managedProjectIds: [],
  },
};

function renderPage() {
  const list = vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <RouteGroupsPage tenant="acme" />
    </QueryClientProvider>,
  );
  return list;
}

describe("model gateway role gating", () => {
  it.each([
    ["tenantAdmin", true],
    ["superAdmin", true],
    ["projectAdmin", false],
    ["auditor", false],
  ])("%s may manage: %s", (role, allowed) => {
    expect(can(ACCESS[role]!, "model_gateway.manage")).toBe(allowed);
  });

  it("puts the model gateway pages in the agent resources group behind the tenant admin action", () => {
    const items = TENANT_NAV.find((g) => g.key === "agentResources")!.items.flatMap(
      (i) => i.children ?? [i],
    );
    expect(items.filter((i) => i.action === "model_gateway.manage").map((i) => i.to)).toEqual([
      "/t/$tenantSlug/config/model-gateway",
      "/t/$tenantSlug/config/route-groups",
      "/t/$tenantSlug/config/model-gateway-pii",
      "/t/$tenantSlug/config/model-gateway-health",
      "/t/$tenantSlug/config/model-virtual-keys",
    ]);
  });

  it("renders the page for tenant admins", async () => {
    mocks.access.mockReturnValue(ACCESS.tenantAdmin);
    const list = renderPage();
    expect(await screen.findByText("还没有路由组")).toBeVisible();
    expect(list).toHaveBeenCalled();
  });

  it("hides everything from a project admin without calling the API", () => {
    mocks.access.mockReturnValue(ACCESS.projectAdmin);
    const list = renderPage();
    expect(screen.getByText("仅租户管理员可用")).toBeVisible();
    expect(screen.queryByRole("button", { name: "新建路由组" })).not.toBeInTheDocument();
    expect(list).not.toHaveBeenCalled();
  });
});
