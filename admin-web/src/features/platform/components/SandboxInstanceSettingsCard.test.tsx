import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  SandboxInstanceSettingsCard,
  warningMinutesValid,
} from "~/features/platform/components/SandboxInstanceSettingsCard";

afterEach(() => vi.restoreAllMocks());

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <SandboxInstanceSettingsCard />
    </QueryClientProvider>,
  );
}

const DEFAULTS = {
  session_restart_notify_tenant_admins: false,
  session_restart_warning_minutes: 0,
  egress_reapply_on_startup: false,
};

it("saves the forced-restart notifications and the startup re-apply switch", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getSandboxInstanceSettings").mockResolvedValue(DEFAULTS);
  const save = vi
    .spyOn(api.platform, "updateSandboxInstanceSettings")
    .mockImplementation(async ({ body }) => ({ ...DEFAULTS, ...body }));
  setup();
  const notify = await screen.findByRole("switch", { name: "强制重启时同时通知租户管理员" });
  expect(notify).not.toBeChecked();
  const saveButton = screen.getByRole("button", { name: "保存" });
  expect(saveButton).toBeDisabled();
  await user.click(notify);
  const minutes = screen.getByRole("textbox", { name: "强制重启前提前提醒（分钟）" });
  await user.clear(minutes);
  await user.type(minutes, "999");
  expect(screen.getByText("请输入 0–240 之间的整数。")).toBeVisible();
  expect(saveButton).toBeDisabled();
  await user.clear(minutes);
  await user.type(minutes, "15");
  await user.click(screen.getByRole("switch", { name: "控制面启动时重新下发出站规则" }));
  await user.click(saveButton);
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: {
        session_restart_notify_tenant_admins: true,
        session_restart_warning_minutes: 15,
        egress_reapply_on_startup: true,
      },
    }),
  );
});

it("shows the error state", async () => {
  vi.spyOn(api.platform, "getSandboxInstanceSettings").mockRejectedValue(new Error("boom"));
  setup();
  expect(await screen.findByRole("alert")).toBeVisible();
});

it("validates the warning minutes", () => {
  expect(warningMinutesValid("0")).toBe(true);
  expect(warningMinutesValid("240")).toBe(true);
  expect(warningMinutesValid("241")).toBe(false);
  expect(warningMinutesValid("-1")).toBe(false);
  expect(warningMinutesValid("")).toBe(false);
});
