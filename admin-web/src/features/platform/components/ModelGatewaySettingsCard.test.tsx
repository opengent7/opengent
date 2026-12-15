import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { toast } from "~/components/ui/toast";
import { ModelGatewaySettingsCard } from "~/features/platform/components/ModelGatewaySettingsCard";
import { tenantKeys } from "~/features/tenants/api";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const DEFAULTS = {
  new_tenant_allow_model_virtual_keys: false,
  personal_tokens_manage_model_keys: false,
  audit_virtual_key_requests: false,
  effort_rounding: "up",
} as const;

function setup() {
  return renderWithQueryClient(<ModelGatewaySettingsCard />);
}

it("shows the defaults and saves every switch", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getModelGatewaySettings").mockResolvedValue(DEFAULTS);
  const save = vi
    .spyOn(api.platform, "updateModelGatewaySettings")
    .mockImplementation(async ({ body }) => ({ ...DEFAULTS, ...body }));
  const { queryClient } = setup();
  const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");
  const newTenants = await screen.findByRole("switch", { name: "新租户默认允许模型 API Key" });
  const pat = screen.getByRole("switch", { name: "允许个人 API Token 管理模型 API Key" });
  const audit = screen.getByRole("switch", { name: "审计每个模型 API Key 推理请求" });
  for (const s of [newTenants, pat, audit]) expect(s).not.toBeChecked();
  expect(screen.queryByTestId("platform-virtual-keys-relay-warning")).toBeNull();
  expect(screen.getByRole("combobox", { name: "推理强度取舍方向" })).toHaveTextContent(
    "取较高的（默认，回答质量优先）",
  );
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(newTenants);
  expect(screen.getByTestId("platform-virtual-keys-relay-warning")).toBeVisible();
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
  await waitFor(() => expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: tenantKeys.root }));
});

it("shows loading and error states", async () => {
  vi.spyOn(api.platform, "getModelGatewaySettings").mockRejectedValue(new Error("boom"));
  setup();
  expect(await screen.findByRole("alert")).toBeVisible();
});

it("toggles tenant subscription plugin approval delegation gate", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getModelGatewaySettings").mockResolvedValue({
    ...DEFAULTS,
    allow_tenant_subscription_plugin_approval: false,
  });
  const save = vi
    .spyOn(api.platform, "updateModelGatewaySettings")
    .mockImplementation(async ({ body }) => ({ ...DEFAULTS, ...body }));
  setup();
  const toggle = await screen.findByRole("switch", {
    name: "允许租户管理员自主批准社区订阅认证插件（D-144）",
  });
  expect(toggle).not.toBeChecked();
  await user.click(toggle);
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: expect.objectContaining({
        allow_tenant_subscription_plugin_approval: true,
      }),
    }),
  );
});

it("requires confirmation before disabling native subscription providers platform-wide", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getModelGatewaySettings").mockResolvedValue({
    ...DEFAULTS,
    allow_subscription_providers: true,
  });
  const save = vi
    .spyOn(api.platform, "updateModelGatewaySettings")
    .mockImplementation(async ({ body }) => ({ ...DEFAULTS, ...body }));
  setup();

  const toggle = await screen.findByRole("switch", {
    name: "允许租户接入原生订阅账户（ChatGPT / GitHub Copilot）",
  });
  expect(toggle).toBeChecked();
  await user.click(toggle);
  await user.click(screen.getByRole("button", { name: "保存" }));

  expect(save).not.toHaveBeenCalled();
  expect(await screen.findByRole("alertdialog")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "确认关闭并清除凭据" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: expect.objectContaining({ allow_subscription_providers: false }),
    }),
  );
});

it("shows disabling subscription providers failure inside the open confirm dialog without a duplicate toast", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getModelGatewaySettings").mockResolvedValue({
    ...DEFAULTS,
    allow_subscription_providers: true,
  });
  vi.spyOn(api.platform, "updateModelGatewaySettings").mockRejectedValue(
    new ApiError(500, "INTERNAL", "boom", {}, "req_disable_subs"),
  );
  const addToast = vi.spyOn(toast, "add");
  setup();

  const toggle = await screen.findByRole("switch", {
    name: "允许租户接入原生订阅账户（ChatGPT / GitHub Copilot）",
  });
  await user.click(toggle);
  await user.click(screen.getByRole("button", { name: "保存" }));

  const dialog = await screen.findByRole("alertdialog");
  await user.click(within(dialog).getByRole("button", { name: "确认关闭并清除凭据" }));

  const alert = await within(dialog).findByRole("alert");
  expect(alert).toHaveTextContent("req_disable_subs");
  expect(addToast).not.toHaveBeenCalled();
});
