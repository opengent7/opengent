import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import type { TenantAccess } from "~/features/access/permissions";
import { CommandMenu } from "~/features/shell/components/CommandMenu";
import { useShellStore } from "~/features/shell/store";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  access: null as TenantAccess | null,
  platform: false,
}));

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mocks.navigate,
}));

vi.mock("~/features/shell/context", () => ({
  useMe: () => ({
    user: { id: "usr_1", email: "admin@acme.test", is_super_admin: true },
    tenants: [
      {
        id: "tnt_acme",
        slug: "acme",
        name: "Acme",
        status: "active",
        role: "tenant_admin",
        managed_project_ids: [],
      },
    ],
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
  mocks.access = ADMIN;
  mocks.platform = false;
  useShellStore.setState({ commandOpen: true });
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

  it("exposes API Token navigation in the account group", async () => {
    const user = userEvent.setup();
    renderMenu();

    const input = await screen.findByRole("combobox");
    await user.type(input, "API Token");
    await user.click(await screen.findByRole("option", { name: "API Token" }));

    expect(mocks.navigate).toHaveBeenCalledWith({ to: "/account/api-tokens" });
  });
});
