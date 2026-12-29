import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import {
  GATEWAY_TEST_TENANT,
  renderGatewaySettingsDrawer,
} from "~/features/settings/components/gatewaySettings.fixtures";

afterEach(() => vi.restoreAllMocks());

it("keeps Phase 3 model gateway opt-in switches off by default and saves them (D-122)", async () => {
  const user = userEvent.setup();
  const save = renderGatewaySettingsDrawer();

  const cont = screen.getByRole("switch", { name: "输出中途断流时自动续写（最多 2 次）" });
  const routing = screen.getByRole("switch", { name: "按内容自动路由（规则与决策模型）" });

  expect(cont).not.toBeChecked();
  expect(routing).not.toBeChecked();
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
  const policyWithPii = {
    ...GATEWAY_TEST_TENANT.security_policy,
    model_gateway_pii_masking: true,
  };
  const save = renderGatewaySettingsDrawer(
    { ...GATEWAY_TEST_TENANT, security_policy: policyWithPii },
    { onOpenPii },
  );

  const manageBtn = screen.getByRole("button", { name: "配置脱敏规则" });
  await user.click(manageBtn);
  expect(onOpenPii).toHaveBeenCalledTimes(1);

  await user.click(screen.getByRole("switch", { name: "输出中途断流时自动续写（最多 2 次）" }));
  await user.click(manageBtn);
  expect(onOpenPii).toHaveBeenCalledTimes(1);
  const prompt = await screen.findByRole("region", { name: "放弃未保存的模型网关设置？" });
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect(prompt).toHaveTextContent("放弃未保存的模型网关设置？");
  await user.click(screen.getByRole("button", { name: "取消" }));
  expect(onOpenPii).toHaveBeenCalledTimes(1);

  await user.click(manageBtn);
  await screen.findByRole("region", { name: "放弃未保存的模型网关设置？" });
  await user.click(screen.getByRole("button", { name: "放弃并前往" }));
  expect(onOpenPii).toHaveBeenCalledTimes(2);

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
