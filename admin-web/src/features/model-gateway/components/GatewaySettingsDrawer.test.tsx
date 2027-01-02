import { type components, OpenGentApiError } from "@opengent/sdk";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { Sheet, SheetContent } from "~/components/ui/sheet";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { GatewaySettingsForm } from "~/features/model-gateway/components/GatewaySettingsDrawerBody";
import { renderWithQueryClient } from "~/test/render";

type Policy = components["schemas"]["TenantSecurityPolicy"];

const BASE_POLICY: Policy = {
  min_sandbox_level: "standard",
  allow_member_capabilities: true,
};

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
  security_policy: BASE_POLICY,
  created_at: "2026-12-04T08:00:00Z",
} as components["schemas"]["Tenant"];

afterEach(() => vi.restoreAllMocks());

describe("GatewaySettingsDrawer and GatewaySettingsForm", () => {
  it("renders GatewaySettingsButton without a numeric guard count badge", () => {
    renderWithQueryClient(<GatewaySettingsButton tenant="acme" />);
    const btn = screen.getByRole("button", { name: "模型网关设置" });
    expect(btn).toBeVisible();
    expect(btn.textContent?.trim()).toBe("模型网关设置");
  });

  it("renders visible headings in daily-first order and scrolls focused section into view", () => {
    const scrollIntoView = vi.fn();
    const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = scrollIntoView;
    try {
      renderWithQueryClient(
        <Sheet open>
          <SheetContent>
            <GatewaySettingsForm
              tenant="acme"
              policy={BASE_POLICY}
              focusSection="protection"
              onClose={vi.fn()}
            />
          </SheetContent>
        </Sheet>,
      );

      const headings = screen.getAllByRole("heading", { level: 3 }).map((h) => h.textContent);
      expect(headings).toEqual([
        "运行与生效方式",
        "模型 API Key",
        "推理防护与隐私",
        "治理与诊断（按需开启）",
      ]);
      expect(scrollIntoView).toHaveBeenCalledWith({ block: "start", behavior: "smooth" });
    } finally {
      HTMLElement.prototype.scrollIntoView = originalScrollIntoView;
    }
  });

  it("hides gateway-only runtime fields and reveals allow_direct_model_keys when instance_model_gateway is off", async () => {
    const user = userEvent.setup();
    const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(BASE_TENANT);
    const onOpenLegacy = vi.fn();

    renderWithQueryClient(
      <Sheet open>
        <SheetContent>
          <GatewaySettingsForm
            tenant="acme"
            policy={BASE_POLICY}
            onClose={vi.fn()}
            onOpenLegacy={onOpenLegacy}
          />
        </SheetContent>
      </Sheet>,
    );

    expect(screen.getByRole("combobox", { name: "没有路由组的协议" })).toBeVisible();
    expect(screen.queryByRole("switch", { name: "允许直接注入供应商 API Key" })).toBeNull();

    await user.click(screen.getByRole("switch", { name: "实例经模型网关使用模型" }));

    expect(screen.queryByRole("combobox", { name: "没有路由组的协议" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "更多运行选项" }));
    expect(screen.queryByRole("combobox", { name: "续接会话换模型时的处理" })).toBeNull();
    expect(screen.queryByRole("combobox", { name: "模型变更需要重启实例时" })).toBeNull();

    const directSwitch = screen.getByRole("switch", { name: "允许直接注入供应商 API Key" });
    expect(directSwitch).toBeChecked();
    await user.click(directSwitch);
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() =>
      expect(save).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({
          instance_model_gateway: false,
          allow_direct_model_keys: false,
        }),
      }),
    );
  });

  it("shows blocking legacy provider names when disabling allow_direct_model_keys fails", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "setSecurityPolicy").mockRejectedValue(
      new OpenGentApiError(409, "INVALID_STATE", "direct providers exist", {
        model_provider_ids: ["mpr_1"],
      }),
    );
    vi.spyOn(api.modelProviders, "list").mockResolvedValue({
      items: [{ id: "mpr_1", name: "Legacy Claude" }],
    } as never);
    const onOpenLegacy = vi.fn();

    renderWithQueryClient(
      <Sheet open>
        <SheetContent>
          <GatewaySettingsForm
            tenant="acme"
            policy={{ ...BASE_POLICY, instance_model_gateway: false }}
            onClose={vi.fn()}
            onOpenLegacy={onOpenLegacy}
          />
        </SheetContent>
      </Sheet>,
    );

    await user.click(screen.getByRole("switch", { name: "允许直接注入供应商 API Key" }));
    await user.click(screen.getByRole("button", { name: "保存" }));

    expect(await screen.findByText(/Legacy Claude/)).toBeVisible();
    await user.click(screen.getByRole("button", { name: "前往兼容供应商" }));
    expect(onOpenLegacy).toHaveBeenCalledTimes(1);
  });

  it("edits model_gateway_pii_masking directly in the drawer while keeping the PII rules link", async () => {
    const user = userEvent.setup();
    const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(BASE_TENANT);
    const onOpenPii = vi.fn();

    renderWithQueryClient(
      <Sheet open>
        <SheetContent>
          <GatewaySettingsForm
            tenant="acme"
            policy={BASE_POLICY}
            onClose={vi.fn()}
            onOpenPii={onOpenPii}
          />
        </SheetContent>
      </Sheet>,
    );

    const piiSwitch = screen.getByRole("switch", { name: "自动脱敏敏感信息（仅内存处理）" });
    expect(piiSwitch).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "配置脱敏规则" }));
    expect(onOpenPii).toHaveBeenCalledTimes(1);

    await user.click(piiSwitch);
    expect(piiSwitch).toBeChecked();
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() =>
      expect(save).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({ model_gateway_pii_masking: true }),
      }),
    );
  });

  it("collapses platform-locked governance switches and gates subscription_plugin_approvals on delegation + provider plugins", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPlugins").mockResolvedValue({
      items: [],
    } as never);

    renderWithQueryClient(
      <Sheet open>
        <SheetContent>
          <GatewaySettingsForm
            tenant="acme"
            policy={{
              ...BASE_POLICY,
              platform_model_gateway_d129: {
                allow_body_capture: false,
                allow_otlp_body_export: false,
                allow_pii_audit_records: false,
                allow_upstream_error_echo: false,
                allow_policy_system_prompt: false,
                allow_policy_regex: false,
                allow_provider_plugins: true,
                allow_tenant_subscription_plugin_approval: true,
                body_capture_max_bytes: 16384,
                body_capture_retention_days: 7,
              },
            }}
            onClose={vi.fn()}
          />
        </SheetContent>
      </Sheet>,
    );

    const lockedSection = screen.getByTestId("d129-locked-section");
    expect(
      within(lockedSection).getByRole("button", { name: "平台未开放的治理功能（7 项）" }),
    ).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("switch", { name: "采集请求与回复内容" })).toBeNull();
    expect(screen.queryByTestId("subscription-plugin-approvals")).toBeNull();

    await user.click(
      screen.getByRole("switch", { name: "允许通过 Magpie / OpenCode v1 插件接入供应商" }),
    );
    expect(screen.getByTestId("subscription-plugin-approvals")).toBeVisible();

    await user.click(
      within(lockedSection).getByRole("button", { name: "平台未开放的治理功能（7 项）" }),
    );
    expect(screen.getByRole("switch", { name: "采集请求与回复内容" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
  });

  it("virtualizes 1,500 subscription approvals with shrink-0 spacers and avoids JSON.stringify on unrelated TTL keystrokes", async () => {
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPlugins").mockResolvedValue({
      items: [],
    } as never);
    const approvals = Array.from({ length: 1500 }, (_, i) => ({
      spec: `@community/sub-${String(i).padStart(4, "0")}@1.0.0`,
      integrity: `sha512-${String(i).padStart(86, "A")}==`,
      tos_ack: true,
    }));

    renderWithQueryClient(
      <Sheet open>
        <SheetContent>
          <GatewaySettingsForm
            tenant="acme"
            policy={{
              ...BASE_POLICY,
              allow_model_virtual_keys: true,
              model_virtual_key_max_ttl_days: 90,
              model_gateway_provider_plugins: true,
              platform_model_gateway_d129: {
                allow_body_capture: false,
                allow_otlp_body_export: false,
                allow_pii_audit_records: false,
                allow_upstream_error_echo: false,
                allow_policy_system_prompt: false,
                allow_policy_regex: false,
                allow_provider_plugins: true,
                allow_tenant_subscription_plugin_approval: true,
                body_capture_max_bytes: 16384,
                body_capture_retention_days: 7,
              },
              subscription_plugin_approvals: approvals,
            }}
            onClose={vi.fn()}
          />
        </SheetContent>
      </Sheet>,
    );

    const list = await screen.findByTestId("subscription-approvals-list");
    expect(list.querySelectorAll("[data-virtual-index]").length).toBeLessThan(30);
    expect(within(list).getByText("@community/sub-0000@1.0.0")).toBeInTheDocument();
    expect(within(list).queryByText("@community/sub-1499@1.0.0")).toBeNull();
    expect(list.querySelector('li[data-slot="list-spacer"]:last-child')?.className).toContain(
      "shrink-0",
    );

    const stringifySpy = vi.spyOn(JSON, "stringify");
    const ttlInput = screen.getByLabelText("模型 API Key 最长有效期（天）");
    fireEvent.change(ttlInput, { target: { value: "60" } });
    fireEvent.change(ttlInput, { target: { value: "45" } });
    expect(
      stringifySpy.mock.calls.filter(([arg]) => Array.isArray(arg) && arg.length > 100),
    ).toEqual([]);

    list.scrollTop = 1500 * 54;
    fireEvent.scroll(list);
    await waitFor(() =>
      expect(within(list).getByText("@community/sub-1499@1.0.0")).toBeInTheDocument(),
    );
  });
});
