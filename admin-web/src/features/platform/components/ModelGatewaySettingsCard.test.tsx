import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { toast } from "~/components/ui/toast";
import { ModelGatewaySettingsCard } from "~/features/platform/components/ModelGatewaySettingsCard";
import { tenantKeys } from "~/features/tenants/api";
import { fillInput, renderWithQueryClient } from "~/test/render";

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

it("shows the defaults, collapses low-frequency defaults, and saves every switch", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getModelGatewaySettings").mockResolvedValue(DEFAULTS);
  const save = vi
    .spyOn(api.platform, "updateModelGatewaySettings")
    .mockImplementation(async ({ body }) => ({ ...DEFAULTS, ...body }));
  const { queryClient } = setup();
  const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");
  const newTenants = await screen.findByRole("switch", { name: "新租户默认允许模型 API Key" });
  expect(newTenants).not.toBeChecked();
  expect(screen.queryByRole("switch", { name: "允许个人 API Token 管理模型 API Key" })).toBeNull();
  expect(screen.queryByTestId("platform-virtual-keys-relay-warning")).toBeNull();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

  await user.click(screen.getByRole("button", { name: "高级模型网关默认选项" }));
  const pat = screen.getByRole("switch", { name: "允许个人 API Token 管理模型 API Key" });
  const audit = screen.getByRole("switch", { name: "审计每个模型 API Key 推理请求" });
  for (const s of [pat, audit]) expect(s).not.toBeChecked();
  expect(screen.getByRole("combobox", { name: "推理强度取舍方向" })).toHaveTextContent(
    "取较高的（默认，回答质量优先）",
  );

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
  await waitFor(() =>
    expect(invalidateSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        queryKey: tenantKeys.root,
        predicate: expect.any(Function),
      }),
    ),
  );
  const tenantFilter = invalidateSpy.mock.calls.find(
    ([arg]) =>
      Array.isArray(arg?.queryKey) &&
      arg.queryKey.length === 1 &&
      arg.queryKey[0] === tenantKeys.root[0],
  )?.[0];
  expect(tenantFilter?.predicate?.({ queryKey: tenantKeys.detail("acme") } as never)).toBe(true);
  expect(
    tenantFilter?.predicate?.({
      queryKey: [...tenantKeys.all("acme"), "model-gateway", "providers"],
    } as never),
  ).toBe(true);
  expect(
    tenantFilter?.predicate?.({
      queryKey: [...tenantKeys.all("acme"), "model-virtual-keys"],
    } as never),
  ).toBe(true);
  expect(
    tenantFilter?.predicate?.({
      queryKey: [...tenantKeys.all("acme"), "instances", "list", {}],
    } as never),
  ).toBe(false);
  expect(
    tenantFilter?.predicate?.({ queryKey: [...tenantKeys.all("acme"), "audit"] } as never),
  ).toBe(false);
});

it("edits body capture limit in KiB and enables retention days whenever PII or error echo is on", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getModelGatewaySettings").mockResolvedValue({
    ...DEFAULTS,
    body_capture_max_bytes: 16384,
    body_capture_retention_days: 7,
  });
  const save = vi
    .spyOn(api.platform, "updateModelGatewaySettings")
    .mockImplementation(async ({ body }) => ({ ...DEFAULTS, ...body }));
  setup();

  const retentionInput = await screen.findByLabelText("采集内容的保留天数");
  expect(retentionInput).toBeDisabled();

  await user.click(screen.getByRole("switch", { name: "允许租户保存 PII 脱敏记录" }));
  expect(retentionInput).toBeEnabled();
  await user.clear(retentionInput);
  await fillInput(user, retentionInput, "14");

  await user.click(screen.getByRole("switch", { name: "允许租户采集请求与回复内容" }));
  const maxKibInput = screen.getByLabelText("请求与回复内容的保存上限（KiB）");
  expect(maxKibInput).toHaveValue(16);
  await user.clear(maxKibInput);
  await fillInput(user, maxKibInput, "32");

  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: expect.objectContaining({
        allow_body_capture: true,
        allow_pii_audit_records: true,
        body_capture_max_bytes: 32768,
        body_capture_retention_days: 14,
      }),
    }),
  );
});

it("shows unified destructive confirm dialog summarizing all toggled-off purge switches", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getModelGatewaySettings").mockResolvedValue({
    ...DEFAULTS,
    allow_body_capture: true,
    allow_pii_audit_records: true,
    allow_subscription_providers: true,
  });
  const save = vi
    .spyOn(api.platform, "updateModelGatewaySettings")
    .mockImplementation(async ({ body }) => ({ ...DEFAULTS, ...body }));
  setup();

  await user.click(await screen.findByRole("switch", { name: "允许租户采集请求与回复内容" }));
  await user.click(
    screen.getByRole("switch", {
      name: "允许租户接入订阅账户（ChatGPT / GitHub Copilot）",
    }),
  );
  await user.click(screen.getByRole("button", { name: "保存" }));

  expect(save).not.toHaveBeenCalled();
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent(/请求与回复内容/);
  expect(dialog).toHaveTextContent(/ChatGPT \/ GitHub Copilot/);

  await user.click(within(dialog).getByRole("button", { name: "确认关闭并清除" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: expect.objectContaining({
        allow_body_capture: false,
        allow_subscription_providers: false,
      }),
    }),
  );
});

it("shows disabling destructive switch failure inside the open confirm dialog without a duplicate toast", async () => {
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
    name: "允许租户接入订阅账户（ChatGPT / GitHub Copilot）",
  });
  await user.click(toggle);
  await user.click(screen.getByRole("button", { name: "保存" }));

  const dialog = await screen.findByRole("alertdialog");
  await user.click(within(dialog).getByRole("button", { name: "确认关闭并清除" }));

  const alert = await within(dialog).findByRole("alert");
  expect(alert).toHaveTextContent("req_disable_subs");
  expect(addToast).not.toHaveBeenCalled();
});
