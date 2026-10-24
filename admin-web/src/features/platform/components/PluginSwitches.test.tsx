import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { PlatformPlugin } from "~/features/model-gateway/api";
import {
  builtInTenantDefault,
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
  expect(screen.getByText(/目前 3 个租户/)).toBeVisible();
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
