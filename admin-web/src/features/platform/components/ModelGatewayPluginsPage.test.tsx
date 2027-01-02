import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { PlatformPlugin } from "~/features/model-gateway/api";
import { PlatformModelGatewayPluginsSection } from "~/features/platform/components/ModelGatewayPluginsPage";

afterEach(() => vi.restoreAllMocks());

const CPA: PlatformPlugin = {
  id: "mgp_00000000000000000000000002",
  plugin_key: "cliproxyapi",
  manifest: {
    plugin_key: "cliproxyapi",
    version: "1.0.0",
    plugin_kind: "external_connector",
    contract_version: "og-model-gateway-plugin-v1",
    sha256: `sha256:${"b".repeat(64)}`,
    connection_mode: "external_service",
    capabilities: ["inference", "health", "models"],
    optional_capabilities: ["oauth"],
    credential_purposes: ["backend_inference", "backend_management"],
    supported_protocols: ["chat", "responses", "anthropic"],
    backend_compatibility_ref: "compatibility/cliproxyapi.json",
    backend_versions: ["v8.0.36"],
  },
  compatibility: {
    source: { upstream: "router-for-me/CLIProxyAPI", license: "MIT" },
    locked_versions: [{ version: "v8.0.36" }],
    verified_capabilities: ["inference", "health", "models"],
    known_issues: [],
    verified_at: "2026-10-22",
  },
  platform_status: "allowed",
  tenants_with_connections: 3,
  updated_at: "2026-10-24T08:00:00Z",
};

it("uses compact technical details, localizes capability labels, and requires typing key on deny when tenants have connections", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGatewayPlugins, "listPlatform").mockResolvedValue({ items: [CPA] } as never);
  const deny = vi
    .spyOn(api.modelGatewayPlugins, "deny")
    .mockResolvedValue({ ...CPA, platform_status: "denied" } as never);
  render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <PlatformModelGatewayPluginsSection />
    </QueryClientProvider>,
  );
  const card = await screen.findByTestId("plugin-cliproxyapi");
  expect(within(card).getByText("平台允许")).toBeInTheDocument();
  expect(within(card).getByText(/3 个租户有连接/)).toBeInTheDocument();
  expect(within(card).getByLabelText("oauth: 不支持：尚未验证")).toHaveTextContent("OAuth 登录");
  expect(within(card).queryByTestId("plugin-digest-cliproxyapi")).toBeNull();
  await user.click(within(card).getByRole("button", { name: "技术信息" }));
  expect(within(card).getByTestId("plugin-digest-cliproxyapi")).toBeVisible();

  await user.click(within(card).getByRole("button", { name: "禁止" }));
  const dialog = await screen.findByRole("alertdialog");
  const confirm = within(dialog).getByRole("button", { name: "禁止" });
  expect(confirm).toBeDisabled();
  await fillInput(user, within(dialog).getByRole("textbox"), "cliproxyapi");
  await user.click(confirm);
  await waitFor(() =>
    expect(deny).toHaveBeenCalledWith({ path: { plugin: "mgp_00000000000000000000000002" } }),
  );
});

it("allows denying without typing the plugin key when no tenant has connections", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGatewayPlugins, "listPlatform").mockResolvedValue({
    items: [{ ...CPA, tenants_with_connections: 0 }],
  } as never);
  const deny = vi
    .spyOn(api.modelGatewayPlugins, "deny")
    .mockResolvedValue({ ...CPA, tenants_with_connections: 0, platform_status: "denied" } as never);
  render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <PlatformModelGatewayPluginsSection />
    </QueryClientProvider>,
  );

  const card = await screen.findByTestId("plugin-cliproxyapi");
  await user.click(within(card).getByRole("button", { name: "禁止" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(within(dialog).queryByRole("textbox")).toBeNull();
  const confirm = within(dialog).getByRole("button", { name: "禁止" });
  expect(confirm).toBeEnabled();
  await user.click(confirm);
  await waitFor(() =>
    expect(deny).toHaveBeenCalledWith({ path: { plugin: "mgp_00000000000000000000000002" } }),
  );
});

it("paginates >20 plugins at 25/page and mounts ConfirmDialog only when opened", async () => {
  const user = userEvent.setup();
  const many = Array.from({ length: 60 }, (_, idx) => ({
    ...CPA,
    id: `mgp_${String(idx).padStart(26, "0")}`,
    plugin_key: `plugin-${String(idx).padStart(3, "0")}`,
    tenants_with_connections: 0,
  }));
  vi.spyOn(api.modelGatewayPlugins, "listPlatform").mockResolvedValue({ items: many } as never);
  render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <PlatformModelGatewayPluginsSection />
    </QueryClientProvider>,
  );

  expect(await screen.findByTestId("plugin-plugin-000")).toBeVisible();
  expect(screen.queryByTestId("plugin-plugin-025")).toBeNull();
  expect(screen.queryByRole("alertdialog")).toBeNull();

  await user.click(screen.getByRole("button", { name: "下一页" }));
  expect(await screen.findByTestId("plugin-plugin-025")).toBeVisible();
  expect(screen.queryByTestId("plugin-plugin-000")).toBeNull();
});
