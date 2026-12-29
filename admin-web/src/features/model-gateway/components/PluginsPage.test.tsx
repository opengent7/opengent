import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { TenantPlugin } from "~/features/model-gateway/api";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { PluginList } from "~/features/model-gateway/components/PluginsPage";
import { renderWithQueryClient } from "~/test/render";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const tenant = { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" as const };
const ADMIN: TenantAccess = {
  tenant,
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};
const MEMBER: TenantAccess = { ...ADMIN, tenantRole: "member" };

beforeEach(() => mocks.access.mockReturnValue(ADMIN));
afterEach(() => vi.restoreAllMocks());

const DIGEST = `sha256:${"a".repeat(64)}`;

function plugin(over: Partial<TenantPlugin> & Pick<TenantPlugin, "plugin_key">): TenantPlugin {
  const external = over.plugin_key !== "opengent";
  return {
    id: external ? "mgp_00000000000000000000000002" : "mgp_00000000000000000000000001",
    manifest: {
      plugin_key: over.plugin_key,
      version: external ? "1.0.0" : "1.0.0-magpie.48e59c5b8908",
      plugin_kind: external ? "external_connector" : "native",
      contract_version: "og-model-gateway-plugin-v1",
      sha256: DIGEST,
      connection_mode: external ? "external_service" : "bundled",
      capabilities: ["inference", "health", "models"],
      optional_capabilities: external ? ["accounts.read", "oauth"] : [],
      credential_purposes: external
        ? ["backend_inference", "backend_management"]
        : ["upstream_credential"],
      supported_protocols: ["chat", "responses", "anthropic"],
      backend_compatibility_ref: `compatibility/${over.plugin_key}.json`,
      backend_versions: external ? ["v8.0.36"] : [],
    },
    compatibility: {
      source: external
        ? { upstream: "router-for-me/CLIProxyAPI", license: "MIT" }
        : {
            upstream: "yetone/magpie",
            fork: "opengent7/magpie",
            commit: "48e59c5b8908aac8",
            license: "MIT",
          },
      locked_versions: external
        ? [{ version: "v8.0.36", image: "eceasy/cli-proxy-api:v8.0.36@sha256:bc25" }]
        : [],
      verified_capabilities: ["inference", "health", "models"],
      known_issues: external
        ? [{ code: "upstream_error_text_logged", summary: "upstream error text is logged" }]
        : [],
      verified_at: "2026-10-22",
    },
    platform_status: "allowed",
    status: external ? "disabled" : "enabled",
    status_source: "default",
    available: !external,
    unavailable_reason: external ? "tenant_disabled" : undefined,
    capabilities: external
      ? [
          { capability: "inference", status: "unsupported", reason: "tenant_disabled" },
          { capability: "accounts.read", status: "unsupported", reason: "not_verified" },
        ]
      : [
          { capability: "inference", status: "supported" },
          { capability: "models", status: "supported" },
        ],
    connection_count: external ? 2 : 0,
    ...over,
  };
}

function setup(items: TenantPlugin[]) {
  const list = vi.spyOn(api.modelGatewayPlugins, "list").mockResolvedValue({ items } as never);
  renderWithQueryClient(<PluginList tenant="acme" />);
  return { list };
}

it("shows first-party and external plugins with digest, locked versions, known issues and unsupported capabilities", async () => {
  setup([plugin({ plugin_key: "cliproxyapi" }), plugin({ plugin_key: "opengent" })]);
  const native = await screen.findByTestId("plugin-opengent");
  const cpa = screen.getByTestId("plugin-cliproxyapi");
  expect(native.compareDocumentPosition(cpa) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(within(native).getByText("OpenGent 内置")).toBeInTheDocument();
  expect(within(native).getByText("内置")).toBeInTheDocument();
  expect(within(native).getByText("已启用")).toBeInTheDocument();
  expect(within(native).getByText("不适用（随平台发布）")).toBeInTheDocument();
  expect(within(cpa).getByText("外部服务")).toBeInTheDocument();
  expect(within(cpa).getByText("未启用")).toBeInTheDocument();
  expect(within(cpa).getByTestId("plugin-digest-cliproxyapi")).toHaveTextContent(DIGEST);
  expect(within(cpa).getByText("v8.0.36")).toBeInTheDocument();
  expect(within(cpa).getByText(/CLIProxyAPI 会把错误内容写到标准输出/)).toBeInTheDocument();
  expect(within(cpa).getByText(/本租户未启用该插件，不能新建它的连接/)).toBeInTheDocument();
  expect(within(cpa).getByLabelText("accounts.read: 不支持：尚未验证")).toHaveAttribute(
    "data-status",
    "unsupported",
  );
  expect(within(cpa).getByText("不支持（尚未验证）：accounts.read")).toBeInTheDocument();
  expect(within(native).getByLabelText("models: 可用")).toHaveAttribute("data-status", "supported");
});

it("enables a plugin after confirmation and disables it with a destructive confirmation", async () => {
  const user = userEvent.setup();
  const { list } = setup([plugin({ plugin_key: "cliproxyapi" })]);
  const enable = vi
    .spyOn(api.modelGatewayPlugins, "enable")
    .mockResolvedValue(plugin({ plugin_key: "cliproxyapi", status: "enabled" }) as never);
  const card = await screen.findByTestId("plugin-cliproxyapi");
  await user.click(within(card).getByRole("button", { name: "启用" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("启用 CLIProxyAPI？");
  expect(enable).not.toHaveBeenCalled();
  list.mockResolvedValue({
    items: [
      plugin({
        plugin_key: "cliproxyapi",
        status: "enabled",
        status_source: "tenant",
        available: true,
        unavailable_reason: undefined,
      }),
    ],
  } as never);
  await user.click(within(dialog).getByRole("button", { name: "启用" }));
  await waitFor(() =>
    expect(enable).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { plugin: "mgp_00000000000000000000000002" },
    }),
  );
  await waitFor(() => expect(list).toHaveBeenCalledTimes(2));

  const disable = vi
    .spyOn(api.modelGatewayPlugins, "disable")
    .mockResolvedValue(plugin({ plugin_key: "cliproxyapi" }) as never);
  await user.click(await within(card).findByRole("button", { name: "停用" }));
  const confirm = await screen.findByRole("alertdialog");
  expect(confirm).toHaveTextContent("新请求不再经过 CLIProxyAPI（2 个连接）");
  await user.click(within(confirm).getByRole("button", { name: "停用" }));
  await waitFor(() =>
    expect(disable).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { plugin: "mgp_00000000000000000000000002" },
    }),
  );
});

it("cannot enable a plugin denied by the platform", async () => {
  setup([
    plugin({
      plugin_key: "cliproxyapi",
      platform_status: "denied",
      unavailable_reason: "platform_denied",
    }),
  ]);
  const card = await screen.findByTestId("plugin-cliproxyapi");
  expect(within(card).getByText("平台禁止")).toBeInTheDocument();
  expect(within(card).getByRole("button", { name: "启用" })).toBeDisabled();
  expect(within(card).getByText(/平台禁止了该插件，不能启用/)).toBeInTheDocument();
});

it("renders the loading, empty and error states", async () => {
  const pending = vi
    .spyOn(api.modelGatewayPlugins, "list")
    .mockReturnValue(new Promise(() => {}) as never);
  const { unmount } = renderWithQueryClient(<PluginList tenant="acme" />);
  expect(screen.getByTestId("plugins-loading")).toHaveAttribute("aria-busy", "true");
  unmount();
  pending.mockRestore();

  setup([]);
  expect(await screen.findByText("没有注册的插件")).toBeInTheDocument();
});

it("shows an error when the catalog cannot be loaded", async () => {
  vi.spyOn(api.modelGatewayPlugins, "list").mockRejectedValue(new Error("boom"));
  renderWithQueryClient(<PluginList tenant="acme" />);
  expect(await screen.findByRole("alert")).toBeInTheDocument();
});

it("renders nothing for non-admins (gate)", () => {
  mocks.access.mockReturnValue(MEMBER);
  const list = vi.spyOn(api.modelGatewayPlugins, "list");
  renderWithQueryClient(
    <ModelGatewayGate>
      <PluginList tenant="acme" />
    </ModelGatewayGate>,
  );
  expect(screen.getByText("仅租户管理员可用")).toBeInTheDocument();
  expect(list).not.toHaveBeenCalled();
});
