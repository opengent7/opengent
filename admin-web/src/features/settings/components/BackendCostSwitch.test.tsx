import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { renderGatewaySettingsDrawer } from "~/features/settings/components/gatewaySettings.fixtures";

afterEach(() => vi.restoreAllMocks());

it.each([
  {
    name: "keeps recording backend costs off by default and saves the switch (item 202)",
    label: "记录外部后端实际费用",
    field: "record_backend_cost",
  },
  {
    name: "keeps model gateway loop guard off by default and saves the switch (D-122)",
    label: "自动中断模型复读死循环",
    field: "model_gateway_loop_guard",
  },
])("$name", async ({ label, field }) => {
  const user = userEvent.setup();
  const save = renderGatewaySettingsDrawer();
  const toggle = screen.getByRole("switch", { name: label });
  expect(toggle).not.toBeChecked();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(toggle);
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({ [field]: true }),
    }),
  );
});
