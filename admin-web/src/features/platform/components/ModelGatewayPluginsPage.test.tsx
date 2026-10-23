import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { PlatformPlugin } from "~/features/model-gateway/api";
import { ModelGatewayPluginsPage } from "~/features/platform/components/ModelGatewayPluginsPage";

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

it("lists the platform catalog and denies a plugin only after typing its key", async () => {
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
      <ModelGatewayPluginsPage />
    </QueryClientProvider>,
  );
  const card = await screen.findByTestId("plugin-cliproxyapi");
  expect(within(card).getByText("平台允许")).toBeInTheDocument();
  expect(within(card).getByText(/3 个租户有连接/)).toBeInTheDocument();
  // 平台视图按声明 ∩ 已验证计算能力：oauth 未验证。
  expect(within(card).getByLabelText("oauth: 不支持：锁定版本上未验证")).toBeInTheDocument();

  await user.click(within(card).getByRole("button", { name: "禁止" }));
  const dialog = await screen.findByRole("alertdialog");
  const confirm = within(dialog).getByRole("button", { name: "禁止" });
  expect(confirm).toBeDisabled();
  await user.type(within(dialog).getByRole("textbox"), "cliproxyapi");
  await user.click(confirm);
  await waitFor(() =>
    expect(deny).toHaveBeenCalledWith({ path: { plugin: "mgp_00000000000000000000000002" } }),
  );
});
