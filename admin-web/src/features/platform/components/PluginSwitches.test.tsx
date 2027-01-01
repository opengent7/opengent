import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { PlatformPlugin } from "~/features/model-gateway/api";
import {
  PluginDedicatedManagementField,
  PluginTenantDefaultField,
} from "~/features/platform/components/PluginSwitches";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const PLUGIN = {
  id: "mgp_00000000000000000000000002",
  plugin_key: "cliproxyapi",
  manifest: { plugin_kind: "external_connector" },
  platform_status: "allowed",
  tenants_with_connections: 1,
  tenants_using_default: 3,
  updated_at: "2026-10-24T08:00:00Z",
} as unknown as PlatformPlugin;

const NATIVE_PLUGIN = {
  ...PLUGIN,
  id: "mgp_00000000000000000000000001",
  plugin_key: "opengent",
  manifest: { plugin_kind: "native" },
  tenant_default_status: "disabled",
} as unknown as PlatformPlugin;

it("changes the external plugin tenant default via switch with third-party confirmation", async () => {
  const user = userEvent.setup();
  const set = vi
    .spyOn(api.modelGatewayPlugins, "setTenantDefault")
    .mockResolvedValue({ ...PLUGIN, tenant_default_status: "enabled" });
  renderWithQueryClient(<PluginTenantDefaultField plugin={PLUGIN} name="CLIProxyAPI" />);
  const toggle = screen.getByRole("switch", { name: "租户默认" });
  expect(toggle).not.toBeChecked();
  await user.click(screen.getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText(/目前 3 个租户/)).toBeVisible();
  await user.click(toggle);
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("3 个租户");
  expect(dialog).toHaveTextContent(/第三方部署/);
  expect(set).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: "默认启用" }));
  await waitFor(() =>
    expect(set).toHaveBeenCalledWith({
      path: { plugin: PLUGIN.id },
      body: { tenant_default_status: "enabled" },
    }),
  );
});

it("does not show third-party external warning when enabling a native plugin by default", async () => {
  const user = userEvent.setup();
  renderWithQueryClient(<PluginTenantDefaultField plugin={NATIVE_PLUGIN} name="OpenGent 内置" />);
  await user.click(screen.getByRole("switch", { name: "租户默认" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("3 个租户");
  expect(dialog).not.toHaveTextContent(/第三方/);
});

const EXTERNAL_DEDICATED = {
  ...PLUGIN,
  manifest: {
    plugin_kind: "external_connector",
    capability_tiers: { "accounts.read": "dedicated" },
  },
  allow_dedicated_management: false,
  dedicated_connections: 0,
} as unknown as PlatformPlugin;

it("turns dedicated management on directly and asks before turning it off", async () => {
  const user = userEvent.setup();
  const set = vi
    .spyOn(api.modelGatewayPlugins, "setDedicatedManagement")
    .mockResolvedValue(EXTERNAL_DEDICATED);
  const { rerender } = renderWithQueryClient(
    <PluginDedicatedManagementField plugin={EXTERNAL_DEDICATED} name="CLIProxyAPI" />,
  );
  const toggle = screen.getByRole("switch", { name: "允许专属管理" });
  expect(toggle).not.toBeChecked();
  await user.click(screen.getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText(/目前没有连接申请/)).toBeVisible();
  await user.click(toggle);
  await waitFor(() =>
    expect(set).toHaveBeenCalledWith({
      path: { plugin: PLUGIN.id },
      body: { allow_dedicated_management: true },
    }),
  );
  rerender(
    <PluginDedicatedManagementField
      plugin={{
        ...EXTERNAL_DEDICATED,
        allow_dedicated_management: true,
        dedicated_connections: 2,
      }}
      name="CLIProxyAPI"
    />,
  );
  await user.click(screen.getByRole("switch", { name: "允许专属管理" }));
  expect(await screen.findByRole("alertdialog")).toHaveTextContent(
    "2 个连接从下一个请求起不能再使用后端的全局管理凭据",
  );
  expect(set).toHaveBeenCalledOnce();
  await user.click(screen.getByRole("button", { name: "关闭" }));
  await waitFor(() =>
    expect(set).toHaveBeenLastCalledWith({
      path: { plugin: PLUGIN.id },
      body: { allow_dedicated_management: false },
    }),
  );
});
