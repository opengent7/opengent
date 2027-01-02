import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { RelaySettingsSection } from "~/features/platform/components/RelaySettingsSection";
import { type RelayCertRenewal } from "~/features/platform/relay";

afterEach(() => vi.restoreAllMocks());

const renewal = (over: Partial<RelayCertRenewal> = {}): RelayCertRenewal => ({
  id: "rcr_1",
  relay_name: "relay-hk",
  spki_sha256: "ab".repeat(32),
  status: "pending",
  current_not_after: new Date(Date.now() + 5 * 24 * 3600 * 1000).toISOString(),
  request_count: 2,
  last_requested_at: "2026-10-24T08:00:00Z",
  requested_by: "gateway:gw-0",
  issued_serial: "",
  created_at: "2026-10-24T06:00:00Z",
  updated_at: "2026-10-24T08:00:00Z",
  ...over,
});

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <RelaySettingsSection />
    </QueryClientProvider>,
  );
}

it("shows always-visible inline descriptions, tucks renewal mode in advanced section, and saves settings", async () => {
  vi.spyOn(api.platform, "getRelaySettings").mockResolvedValue({
    platform_entry_chooser: "tenant_admin",
    cert_renewal: "auto",
    relay_available: true,
  });
  vi.spyOn(api.platform, "listRelayCertRenewals").mockResolvedValue({ items: [] });
  const save = vi
    .spyOn(api.platform, "updateRelaySettings")
    .mockImplementation(async ({ body }) => ({ ...body, relay_available: true }));
  const user = userEvent.setup();
  setup();
  expect(await screen.findByText("公网中继")).toBeVisible();
  expect(screen.queryByText("中继证书续期申请")).toBeNull();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(screen.getByRole("combobox", { name: "谁可以选择平台入口" }));
  await user.click(await screen.findByRole("option", { name: "按套餐" }));
  expect(screen.getByText(/套餐允许公网中继的租户/)).toBeVisible();

  await user.click(screen.getByRole("button", { name: "中继证书续期" }));
  await user.click(screen.getByRole("combobox", { name: "中继证书续期" }));
  await user.click(await screen.findByRole("option", { name: "需要超级管理员批准" }));
  expect(screen.getByText(/批准后一小时内取得新证书/)).toBeVisible();

  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: { platform_entry_chooser: "by_plan", cert_renewal: "manual" },
    }),
  );
});

it("collapses into a compact notice banner when relay is not configured and lists renewal requests", async () => {
  vi.spyOn(api.platform, "getRelaySettings").mockResolvedValue({
    platform_entry_chooser: "tenant_admin",
    cert_renewal: "manual",
    relay_available: false,
  });
  vi.spyOn(api.platform, "listRelayCertRenewals").mockResolvedValue({
    items: [renewal(), renewal({ id: "rcr_0", relay_name: "relay-old", status: "issued" })],
  });
  const approve = vi
    .spyOn(api.platform, "approveRelayCertRenewal")
    .mockResolvedValue(renewal({ status: "approved" }));
  const user = userEvent.setup();
  setup();
  expect(await screen.findByTestId("relay-settings-collapsed")).toBeVisible();
  expect(screen.getByText(/没有配置公网中继地址/)).toBeVisible();
  expect(screen.queryByRole("combobox", { name: "谁可以选择平台入口" })).toBeNull();

  await user.click(screen.getByRole("button", { name: "预配置选项" }));
  expect(screen.getByRole("combobox", { name: "谁可以选择平台入口" })).toBeVisible();

  const row = (await screen.findByText("relay-hk")).closest("tr")!;
  expect(within(row).getByText("待批准")).toBeVisible();
  expect(within(row).getByText("即将到期")).toBeVisible();
  expect(screen.getByText("有中继证书将在 14 天内到期，续期仍待批准。")).toBeVisible();
  const issued = screen.getByText("relay-old").closest("tr")!;
  expect(within(issued).queryByRole("button", { name: "批准续期" })).toBeNull();
  await user.click(within(row).getByRole("button", { name: "批准续期" }));
  await user.click(
    within(await screen.findByRole("alertdialog")).getByRole("button", { name: "批准续期" }),
  );
  await waitFor(() => expect(approve).toHaveBeenCalledWith({ path: { renewal: "rcr_1" } }));
});

it("skips listRelayCertRenewals when relay is unavailable in auto mode and deduplicates to 1 call when enabled", async () => {
  vi.spyOn(api.platform, "getRelaySettings").mockResolvedValueOnce({
    platform_entry_chooser: "tenant_admin",
    cert_renewal: "auto",
    relay_available: false,
  });
  const listRenewals = vi
    .spyOn(api.platform, "listRelayCertRenewals")
    .mockResolvedValue({ items: [] });

  setup();
  expect(await screen.findByTestId("relay-settings-collapsed")).toBeVisible();
  expect(listRenewals).not.toHaveBeenCalled();

  vi.spyOn(api.platform, "getRelaySettings").mockResolvedValueOnce({
    platform_entry_chooser: "tenant_admin",
    cert_renewal: "auto",
    relay_available: true,
  });
  setup();
  await waitFor(() => expect(listRenewals).toHaveBeenCalledTimes(1));
});
