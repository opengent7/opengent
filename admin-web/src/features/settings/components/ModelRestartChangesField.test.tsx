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
  created_at: "2026-10-25T08:00:00Z",
} as components["schemas"]["Tenant"];

afterEach(() => vi.restoreAllMocks());

function renderDrawer(tenant = TENANT) {
  const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(tenant);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <Sheet open>
        <SheetContent>
          <GatewaySettingsForm tenant="acme" policy={tenant.security_policy} onClose={() => {}} />
        </SheetContent>
      </Sheet>
    </QueryClientProvider>,
  );
  return save;
}

it("defaults to applying model changes on the next start and saves another choice (items 219, 220, 239)", async () => {
  const user = userEvent.setup();
  const save = renderDrawer();
  const select = screen.getByRole("combobox", { name: "模型变更需要重启实例时" });
  expect(select).toHaveTextContent("下次启动时生效（默认）");
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(select);
  await user.click(await screen.findByRole("option", { name: "实例空闲时自动重启" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({ model_gateway_restart_changes: "idle_restart" }),
    }),
  );
});

it("shows the saved choice without marking the form dirty", () => {
  renderDrawer({
    ...TENANT,
    security_policy: { ...TENANT.security_policy, model_gateway_restart_changes: "warn" },
  });
  expect(screen.getByRole("combobox", { name: "模型变更需要重启实例时" })).toHaveTextContent(
    "提醒成员重启",
  );
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
});
