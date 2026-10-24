import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ModelGatewaySettingsCard } from "~/features/platform/components/ModelGatewaySettingsCard";

afterEach(() => vi.restoreAllMocks());

const DEFAULTS = {
  new_tenant_allow_model_virtual_keys: false,
  personal_tokens_manage_model_keys: false,
  audit_virtual_key_requests: false,
  effort_rounding: "up",
} as const;

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ModelGatewaySettingsCard />
    </QueryClientProvider>,
  );
}

it("shows the defaults and saves every switch", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getModelGatewaySettings").mockResolvedValue(DEFAULTS);
  const save = vi
    .spyOn(api.platform, "updateModelGatewaySettings")
    .mockImplementation(async ({ body }) => ({ ...DEFAULTS, ...body }));
  setup();
  const newTenants = await screen.findByRole("switch", { name: "新租户默认允许模型 API Key" });
  const pat = screen.getByRole("switch", { name: "允许个人 API Token 管理模型 API Key" });
  const audit = screen.getByRole("switch", { name: "审计每个模型 API Key 推理请求" });
  for (const s of [newTenants, pat, audit]) expect(s).not.toBeChecked();
  expect(screen.getByRole("combobox", { name: "推理强度取舍方向" })).toHaveTextContent(
    "取较高的（默认，回答质量优先）",
  );
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(newTenants);
  await user.click(pat);
  await user.click(audit);
  await user.click(screen.getByRole("combobox", { name: "推理强度取舍方向" }));
  await user.click(await screen.findByRole("option", { name: "取较低的（更省 Token、更快）" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: {
        new_tenant_allow_model_virtual_keys: true,
        personal_tokens_manage_model_keys: true,
        audit_virtual_key_requests: true,
        effort_rounding: "down",
      },
    }),
  );
});

it("shows loading and error states", async () => {
  vi.spyOn(api.platform, "getModelGatewaySettings").mockRejectedValue(new Error("boom"));
  setup();
  expect(await screen.findByRole("alert")).toBeVisible();
});
