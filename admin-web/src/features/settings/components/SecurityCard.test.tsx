import { type components, OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { Sheet, SheetContent } from "~/components/ui/sheet";
import { GatewaySettingsForm } from "~/features/model-gateway/components/GatewaySettingsDrawerBody";
import { SecurityCard, securityCardPolicyKey } from "~/features/settings/components/SecurityCard";

const BASE_TENANT = {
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
  security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
  created_at: "2026-12-04T08:00:00Z",
} as components["schemas"]["Tenant"];

function renderSecurityCard(tenant: components["schemas"]["Tenant"]) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const root = createRootRoute({
    component: () => (
      <QueryClientProvider client={client}>
        <SecurityCard tenant={tenant} />
      </QueryClientProvider>
    ),
  });
  const gw = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/model-gateway",
  });
  const router = createRouter({
    routeTree: root.addChildren([gw]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  return render(<RouterProvider router={router} />);
}

afterEach(() => vi.restoreAllMocks());

describe("SecurityCard & GatewaySettingsForm single-source-of-truth", () => {
  it("keeps advanced section collapsed for gateway-only flags and scopes remount key to own fields", async () => {
    const gatewayOffTenant = {
      ...BASE_TENANT,
      security_policy: {
        ...BASE_TENANT.security_policy,
        instance_model_gateway: false,
        allow_direct_model_keys: false,
        model_gateway_loop_guard: true,
        model_gateway_unrouted_keys: "block_all" as const,
      },
    };
    expect(securityCardPolicyKey(gatewayOffTenant)).toBe(securityCardPolicyKey(BASE_TENANT));
    expect(
      securityCardPolicyKey({
        ...BASE_TENANT,
        security_policy: { ...BASE_TENANT.security_policy, allow_mcp_endpoint: true },
      }),
    ).not.toBe(securityCardPolicyKey(BASE_TENANT));

    renderSecurityCard(gatewayOffTenant);
    const advanced = await screen.findByTestId("security-advanced-section");
    expect(advanced.querySelector("button")).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("switch", { name: "允许直接注入供应商 API Key" })).toBeNull();
  });

  it("shows human-readable sandbox level descriptions and links to model gateway outside the save card", async () => {
    const user = userEvent.setup();
    renderSecurityCard(BASE_TENANT);

    expect(
      await screen.findByText("常规 Linux 容器隔离，启动最快，适合低风险开发任务。"),
    ).toBeVisible();
    await user.click(screen.getByRole("button", { name: "gVisor 沙箱 (gvisor)" }));
    expect(screen.getByText("用户态内核拦截系统调用，兼顾性能与多租户安全隔离。")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Kata 虚拟机 (kata)" }));
    expect(screen.getByText("独立轻量虚拟机内核隔离，适合高合规或不可信代码场景。")).toBeVisible();

    const gwLink = screen.getByRole("link", { name: "前往模型网关" });
    expect(gwLink).toHaveAttribute("href", "/t/acme/config/model-gateway");
  });

  it("defaults instance_model_gateway to on in GatewaySettingsForm and saves false when toggled off", async () => {
    const user = userEvent.setup();
    const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(BASE_TENANT);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    const root = createRootRoute({
      component: () => (
        <QueryClientProvider client={client}>
          <Sheet open>
            <SheetContent>
              <GatewaySettingsForm
                tenant="acme"
                policy={BASE_TENANT.security_policy}
                onClose={() => {}}
              />
            </SheetContent>
          </Sheet>
        </QueryClientProvider>
      ),
    });
    const legacy = createRoute({
      getParentRoute: () => root,
      path: "/t/$tenantSlug/config/model-providers",
    });
    const router = createRouter({
      routeTree: root.addChildren([legacy]),
      history: createMemoryHistory({ initialEntries: ["/"] }),
    });
    render(<RouterProvider router={router} />);

    const toggle = await screen.findByRole("switch", { name: "实例经模型网关使用模型" });
    expect(toggle).toBeChecked();
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
    expect(screen.queryByLabelText("模型 API Key 最长有效期（天）")).toBeNull();
    await user.click(screen.getByRole("switch", { name: "允许签发模型 API Key" }));
    expect(screen.getByLabelText("模型 API Key 最长有效期（天）")).toBeVisible();
    await user.click(screen.getByRole("switch", { name: "允许签发模型 API Key" }));
    expect(screen.queryByLabelText("模型 API Key 最长有效期（天）")).toBeNull();

    await user.click(toggle);
    expect(toggle).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() =>
      expect(save).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({ instance_model_gateway: false }),
      }),
    );
  });

  it("shows a field-specific error when saving a platform-locked D-129 switch returns 409 INVALID_STATE", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "setSecurityPolicy").mockRejectedValue(
      new OpenGentApiError(409, "INVALID_STATE", "platform switch disabled", {
        field: "model_gateway_policy_system_prompt",
      }),
    );
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    const root = createRootRoute({
      component: () => (
        <QueryClientProvider client={client}>
          <Sheet open>
            <SheetContent>
              <GatewaySettingsForm
                tenant="acme"
                policy={{
                  ...BASE_TENANT.security_policy,
                  platform_model_gateway_d129: {
                    allow_body_capture: true,
                    allow_otlp_body_export: true,
                    allow_pii_audit_records: true,
                    allow_upstream_error_echo: true,
                    allow_policy_system_prompt: true,
                    allow_policy_regex: true,
                    allow_provider_plugins: true,
                    body_capture_max_bytes: 65536,
                    body_capture_retention_days: 7,
                  },
                }}
                onClose={() => {}}
              />
            </SheetContent>
          </Sheet>
        </QueryClientProvider>
      ),
    });
    const router = createRouter({
      routeTree: root,
      history: createMemoryHistory({ initialEntries: ["/"] }),
    });
    render(<RouterProvider router={router} />);

    await user.click(await screen.findByRole("switch", { name: "允许策略注入系统提示词" }));
    await user.click(screen.getByRole("button", { name: "保存" }));

    expect(await screen.findByText(/平台尚未允许「允许策略注入系统提示词」/)).toBeVisible();
  });
});
