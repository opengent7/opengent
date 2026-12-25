import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import type { TenantAccess } from "~/features/access/permissions";
import { CommandMenu } from "~/features/shell/components/CommandMenu";
import { useShellStore } from "~/features/shell/store";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  locationCalls: vi.fn(),
  pathname: "/t/acme",
  access: null as TenantAccess | null,
  platform: false,
  tenants: [
    {
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active" as const,
      role: "tenant_admin" as const,
      managed_project_ids: [] as string[],
    },
  ],
}));

vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  useNavigate: () => mocks.navigate,
  useLocation: ({ select }: { select: (location: { pathname: string }) => string }) => {
    mocks.locationCalls();
    return select({ pathname: mocks.pathname });
  },
}));

vi.mock("~/features/shell/context", () => ({
  useMe: () => ({
    user: { id: "usr_1", email: "admin@acme.test", is_super_admin: true },
    tenants: mocks.tenants,
  }),
  useCurrentAccess: () => mocks.access,
  useCurrentTenant: () => ({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      instance_model_gateway: true,
    },
  }),
  useIsPlatformArea: () => mocks.platform,
}));

const TENANT_REF = { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" as const };
const ADMIN: TenantAccess = {
  tenant: TENANT_REF,
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};
const AUDITOR: TenantAccess = { ...ADMIN, tenantRole: "auditor" };

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

beforeEach(() => {
  mocks.navigate.mockReset();
  mocks.locationCalls.mockReset();
  mocks.pathname = "/t/acme";
  mocks.access = ADMIN;
  mocks.platform = false;
  mocks.tenants = [
    {
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      role: "tenant_admin",
      managed_project_ids: [],
    },
  ];
  useShellStore.setState({ commandOpen: true, lastConsolePath: null });
});

afterEach(() => {
  useShellStore.setState({ commandOpen: false });
  vi.restoreAllMocks();
});

function renderMenu() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <CommandMenu />
    </QueryClientProvider>,
  );
}

describe("CommandMenu merged sub-view aliases", () => {
  it("finds live diagnostics by health/cooldown keywords and navigates with view=health", async () => {
    const user = userEvent.setup();
    renderMenu();

    const input = await screen.findByRole("combobox");
    await user.type(input, "健康");
    const item = await screen.findByRole("option", { name: "实时诊断" });
    await user.click(item);

    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug/config/route-groups",
      params: { tenantSlug: "acme" },
      search: { view: "health" },
    });
  });

  it("navigates to PII masking and plugins drawer aliases via keyword-only terms with exact search params", async () => {
    const user = userEvent.setup();
    renderMenu();

    const input = await screen.findByRole("combobox");
    await user.type(input, "敏感词");
    await user.click(await screen.findByRole("option", { name: "PII 脱敏" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/config/model-gateway-policies",
      params: { tenantSlug: "acme" },
      search: { tab: "pii" },
    });

    useShellStore.setState({ commandOpen: true });
    const input2 = await screen.findByRole("combobox");
    await user.clear(input2);
    await user.type(input2, "外部连接器");
    await user.click(await screen.findByRole("option", { name: "模型网关插件" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/config/model-gateway",
      params: { tenantSlug: "acme" },
      search: { drawer: "plugins" },
    });
    useShellStore.setState({ commandOpen: true });
    const input3 = await screen.findByRole("combobox");
    await user.clear(input3);
    await user.type(input3, "网关设置");
    await user.click(await screen.findByRole("option", { name: "模型网关设置" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/config/model-gateway",
      params: { tenantSlug: "acme" },
      search: { drawer: "settings" },
    });
  });

  it("hides admin-only gateway aliases from read-only auditors while keeping permitted pages", async () => {
    mocks.access = AUDITOR;
    renderMenu();

    await screen.findByRole("combobox");
    expect(await screen.findByRole("option", { name: "策略与防护" })).toBeVisible();
    expect(screen.queryByRole("option", { name: "实时诊断" })).toBeNull();
    expect(screen.queryByRole("option", { name: "PII 脱敏" })).toBeNull();
    expect(screen.queryByRole("option", { name: "模型网关插件" })).toBeNull();
    expect(screen.queryByRole("option", { name: "模型网关设置" })).toBeNull();
  });

  it("exposes platform gateway plugins alias via keyword-only search targeting /platform/settings?tab=gateway", async () => {
    const user = userEvent.setup();
    mocks.access = null;
    mocks.platform = true;
    renderMenu();

    const input = await screen.findByRole("combobox");
    await user.type(input, "外部连接器");
    await user.click(await screen.findByRole("option", { name: "模型网关插件" }));

    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/platform/settings",
      search: { tab: "gateway" },
    });
  });

  it("finds tenant sub-tabs and regular leaves via bilingual keywords like sso and egress", async () => {
    const user = userEvent.setup();
    renderMenu();

    const input = await screen.findByRole("combobox");
    await user.type(input, "sso");
    expect(screen.queryByRole("option", { name: "概览" })).toBeNull();
    await user.click(await screen.findByRole("option", { name: "企业单点登录（SSO）" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/settings",
      params: { tenantSlug: "acme" },
      search: { tab: "sso" },
    });

    useShellStore.setState({ commandOpen: true });
    const input2 = await screen.findByRole("combobox");
    await user.clear(input2);
    await user.type(input2, "egress");
    await user.click(await screen.findByRole("option", { name: "出站放行审批" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/config/egress",
      params: { tenantSlug: "acme" },
      search: { tab: "requests", status: "pending" },
    });
  });

  it("hides customImagesPolicy from project admins who lack settings.view and preserves section on tenant switch", async () => {
    const user = userEvent.setup();
    mocks.access = {
      tenant: TENANT_REF,
      isSuperAdmin: false,
      tenantRole: "member",
      viaPlatform: false,
      managedProjectIds: ["prj_1"],
    };
    mocks.pathname = "/t/acme/projects";
    renderMenu();

    await screen.findByRole("combobox");
    expect(screen.queryByRole("option", { name: "镜像策略与默认镜像" })).toBeNull();

    await user.click(await screen.findByRole("option", { name: "Acme" }));
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug/projects",
      params: { tenantSlug: "acme" },
    });
  });

  it("shows Back to console in Pages group when opened from account pages", async () => {
    const user = userEvent.setup();
    mocks.access = null;
    mocks.platform = false;
    mocks.pathname = "/account/api-tokens";
    useShellStore.setState({ commandOpen: true, lastConsolePath: "/t/acme/users?q=alice" });
    renderMenu();

    const backOption = await screen.findByRole("option", { name: "返回控制台" });
    await user.click(backOption);
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/acme/users",
      search: { q: "alice" },
    });
  });

  it("short-circuits closed state without calling useLocation and mounts on Cmd+K", async () => {
    const user = userEvent.setup();
    useShellStore.setState({ commandOpen: false });
    const { container } = renderMenu();

    expect(container.firstChild).toBeNull();
    expect(mocks.locationCalls).not.toHaveBeenCalled();

    await user.keyboard("{Meta>}k{/Meta}");
    expect(await screen.findByRole("combobox")).toBeVisible();
    expect(mocks.locationCalls).toHaveBeenCalled();
  });

  it("caps large tenant lists to 60 items while keeping deep matches searchable", async () => {
    const user = userEvent.setup();
    mocks.tenants = Array.from({ length: 150 }, (_, i) => ({
      id: `tnt_${i}`,
      slug: `tenant-${i}`,
      name: `Tenant Org ${i}`,
      status: "active",
      role: "tenant_admin",
      managed_project_ids: [],
    }));
    renderMenu();

    const input = await screen.findByRole("combobox");
    const tenantOptions = screen
      .getAllByRole("option")
      .filter((el) => el.textContent?.startsWith("Tenant Org "));
    expect(tenantOptions).toHaveLength(59);
    expect(screen.getByText(/60.*151/)).toBeVisible();

    await user.type(input, "Tenant Org 142");
    const match = await screen.findByRole("option", { name: "Tenant Org 142" });
    await user.click(match);
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug",
      params: { tenantSlug: "tenant-142" },
    });
  });
});
