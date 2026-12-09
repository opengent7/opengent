import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { Sheet, SheetContent } from "~/components/ui/sheet";
import { GatewaySettingsForm } from "~/features/model-gateway/components/GatewaySettingsDrawer";

const TENANT = {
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

afterEach(() => vi.restoreAllMocks());

it("keeps Phase 3 model gateway opt-in switches off by default and saves them (D-122)", async () => {
  const user = userEvent.setup();
  const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(TENANT);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <Sheet open>
        <SheetContent>
          <GatewaySettingsForm tenant="acme" policy={TENANT.security_policy} onClose={() => {}} />
        </SheetContent>
      </Sheet>
    </QueryClientProvider>,
  );

  const cont = screen.getByRole("switch", { name: "输出中途断流时自动续写（最多 2 次）" });
  const routing = screen.getByRole("switch", { name: "按内容自动路由（规则与决策模型）" });

  expect(cont).not.toBeChecked();
  expect(routing).not.toBeChecked();
  // PII masking toggle is single-sourced under Policies > PII masking (only status summary shown here).
  expect(screen.queryByRole("switch", { name: "自动脱敏敏感信息（仅内存处理）" })).toBeNull();
  expect(screen.getByText("自动脱敏敏感信息（仅内存处理）")).toBeVisible();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

  await user.click(cont);
  await user.click(routing);
  await user.click(screen.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({
        model_gateway_stream_continuation: true,
        model_gateway_content_routing: true,
      }),
    }),
  );
});

it("preserves model_gateway_pii_masking on save and guards unsaved changes before navigating to PII rules", async () => {
  const user = userEvent.setup();
  const onOpenPii = vi.fn();
  const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(TENANT);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const policyWithPii = { ...TENANT.security_policy, model_gateway_pii_masking: true };
  render(
    <QueryClientProvider client={client}>
      <Sheet open>
        <SheetContent>
          <GatewaySettingsForm
            tenant="acme"
            policy={policyWithPii}
            onClose={() => {}}
            onOpenPii={onOpenPii}
          />
        </SheetContent>
      </Sheet>
    </QueryClientProvider>,
  );

  // Clean form navigates straight to PII rules without confirmation.
  const manageBtn = screen.getByRole("button", { name: "配置脱敏规则" });
  await user.click(manageBtn);
  expect(onOpenPii).toHaveBeenCalledTimes(1);

  // Dirty form asks for confirmation before discarding unsaved changes.
  await user.click(screen.getByRole("switch", { name: "输出中途断流时自动续写（最多 2 次）" }));
  await user.click(manageBtn);
  expect(onOpenPii).toHaveBeenCalledTimes(1);
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("放弃未保存的网关设置？");
  await user.click(screen.getByRole("button", { name: "取消" }));
  expect(onOpenPii).toHaveBeenCalledTimes(1);

  // Confirming "Discard & continue" proceeds to PII masking.
  await user.click(manageBtn);
  await screen.findByRole("alertdialog");
  await user.click(screen.getByRole("button", { name: "放弃并前往" }));
  expect(onOpenPii).toHaveBeenCalledTimes(2);

  // Saving other switches keeps model_gateway_pii_masking intact.
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({
        model_gateway_pii_masking: true,
        model_gateway_stream_continuation: true,
      }),
    }),
  );
});
