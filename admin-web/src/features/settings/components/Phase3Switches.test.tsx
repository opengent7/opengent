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

  const cont = screen.getByRole("switch", { name: "跨协议流中断有界续写" });
  const pii = screen.getByRole("switch", { name: "纯内存规则 PII 脱敏回填" });
  const routing = screen.getByRole("switch", { name: "内容路由与决策模型" });

  expect(cont).not.toBeChecked();
  expect(pii).not.toBeChecked();
  expect(routing).not.toBeChecked();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

  await user.click(cont);
  await user.click(pii);
  await user.click(routing);
  await user.click(screen.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({
        model_gateway_stream_continuation: true,
        model_gateway_pii_masking: true,
        model_gateway_content_routing: true,
      }),
    }),
  );
});
