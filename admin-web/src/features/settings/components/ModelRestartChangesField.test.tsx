import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import {
  GATEWAY_TEST_TENANT,
  renderGatewaySettingsDrawer,
} from "~/features/settings/components/gatewaySettings.fixtures";

afterEach(() => vi.restoreAllMocks());

it("defaults to applying model changes on the next start and saves another choice (items 219, 220, 239)", async () => {
  const user = userEvent.setup();
  const save = renderGatewaySettingsDrawer();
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
  renderGatewaySettingsDrawer({
    ...GATEWAY_TEST_TENANT,
    security_policy: {
      ...GATEWAY_TEST_TENANT.security_policy,
      model_gateway_restart_changes: "warn",
    },
  });
  expect(screen.getByRole("combobox", { name: "模型变更需要重启实例时" })).toHaveTextContent(
    "提醒成员重启",
  );
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
});
