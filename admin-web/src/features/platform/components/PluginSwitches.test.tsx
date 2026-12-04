import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { PlatformPlugin } from "~/features/model-gateway/api";
import {
  builtInTenantDefault,
  PluginDedicatedManagementField,
  PluginIntegrityAlert,
  PluginTenantDefaultField,
} from "~/features/platform/components/PluginSwitches";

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

function wrap(node: React.ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

it("falls back to the built-in default for servers that don't report it", () => {
  expect(builtInTenantDefault(PLUGIN)).toBe("disabled");
  expect(
    builtInTenantDefault({
      ...PLUGIN,
      manifest: { plugin_kind: "native" },
    } as unknown as PlatformPlugin),
  ).toBe("enabled");
});

it("changes the tenant default after confirmation", async () => {
  const user = userEvent.setup();
  const set = vi
    .spyOn(api.modelGatewayPlugins, "setTenantDefault")
    .mockResolvedValue({ ...PLUGIN, tenant_default_status: "enabled" });
  wrap(<PluginTenantDefaultField plugin={PLUGIN} name="CLIProxyAPI" />);
  const select = screen.getByRole("combobox", { name: "租户默认" });
  expect(select).toHaveTextContent("默认停用");
  await user.click(screen.getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText(/目前 3 个租户/)).toBeVisible();
  await user.click(select);
  await user.click(await screen.findByRole("option", { name: "默认启用" }));
  expect(await screen.findByRole("alertdialog")).toHaveTextContent("3 个租户");
  expect(set).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: "默认启用" }));
  await waitFor(() =>
    expect(set).toHaveBeenCalledWith({
      path: { plugin: PLUGIN.id },
      body: { tenant_default_status: "enabled" },
    }),
  );
});

it("shows the digest mismatch only when the plugin failed its check", () => {
  const { rerender } = render(<PluginIntegrityAlert integrity="verified" name="OpenGent" />);
  expect(screen.queryByTestId("plugin-digest-mismatch")).toBeNull();
  rerender(
    <PluginIntegrityAlert integrity="digest_mismatch" builtDigest="sha256:abc" name="OpenGent" />,
  );
  expect(screen.getByTestId("plugin-digest-mismatch")).toHaveTextContent("摘要校验失败");
  expect(screen.getByText(/sha256:abc/)).toBeVisible();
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
  const { rerender } = render(
    <QueryClientProvider client={new QueryClient()}>
      <PluginDedicatedManagementField plugin={EXTERNAL_DEDICATED} name="CLIProxyAPI" />
    </QueryClientProvider>,
  );
  const toggle = screen.getByRole("switch", { name: "允许专属管理" });
  expect(toggle).not.toBeChecked();
  await user.click(screen.getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText(/目前没有连接申请该级别/)).toBeVisible();
  await user.click(toggle);
  await waitFor(() =>
    expect(set).toHaveBeenCalledWith({
      path: { plugin: PLUGIN.id },
      body: { allow_dedicated_management: true },
    }),
  );
  rerender(
    <QueryClientProvider client={new QueryClient()}>
      <PluginDedicatedManagementField
        plugin={{
          ...EXTERNAL_DEDICATED,
          allow_dedicated_management: true,
          dedicated_connections: 2,
        }}
        name="CLIProxyAPI"
      />
    </QueryClientProvider>,
  );
  await user.click(screen.getByRole("switch", { name: "允许专属管理" }));
  expect(await screen.findByRole("alertdialog")).toHaveTextContent(
    "2 个连接会从下一个请求起失去专属后端级别",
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

it("does not offer dedicated management for a plugin without the dedicated level", () => {
  wrap(
    <PluginDedicatedManagementField
      plugin={{ ...PLUGIN, manifest: { plugin_kind: "native" } } as unknown as PlatformPlugin}
      name="OpenGent"
    />,
  );
  expect(screen.queryByRole("switch")).toBeNull();
});
