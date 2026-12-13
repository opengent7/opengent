import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import type { GatewayProvider, ProviderCapabilities } from "~/features/model-gateway/api";
import { DeleteProviderDialog } from "~/features/model-gateway/components/DeleteProviderDialog";

beforeEach(() => {
  vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.modelGateway, "previewDeleteProvider").mockResolvedValue({
    provider_id: PROVIDER.id,
    affected_route_groups: [],
    affected_policies: [],
  } as never);
});

afterEach(() => vi.restoreAllMocks());

const PROVIDER: GatewayProvider = {
  id: "mgw_napi",
  plugin_key: "new-api",
  conversion: "opengent",
  provider_kind: "external_connector",
  plugin_version: "1.4.0",
  name: "napi-self",
  upstream_provider: "",
  upstream_base_url: "",
  backend_version: "",
  inference_base_url: "https://napi.example.com",
  inference_key_last4: "abcd",
  management_base_url: "https://napi.example.com",
  management_key_last4: "mgmt",
  external_scope_ref: "42",
  management_scope: "self",
  management_identity: "42",
  management_result: "ok",
  status: "active",
  allowed_project_ids: [],
  model_sync: "off",
  fetch_models: true,
  auto_disable_missing: false,
  disable_on_empty_list: false,
  notify_email: false,
  created_at: "2026-10-25T08:00:00Z",
  updated_at: "2026-10-25T08:00:00Z",
};

function caps(supported: boolean): ProviderCapabilities {
  return {
    provider_id: PROVIDER.id,
    plugin_key: "new-api",
    plugin_version: "1.4.0",
    available_tiers: ["inference", "self"],
    items: [
      supported
        ? { capability: "tokens.issue", tier: "self", status: "supported" }
        : {
            capability: "tokens.issue",
            tier: "self",
            status: "unsupported",
            reason: "credential_scope_missing",
          },
    ],
  };
}

function renderDialog(provider: GatewayProvider = PROVIDER) {
  const onDeleted = vi.fn();
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <DeleteProviderDialog
        tenant="acme"
        provider={provider}
        onClose={() => undefined}
        onDeleted={onDeleted}
      />
    </QueryClientProvider>,
  );
  return { onDeleted };
}

async function confirm(user: ReturnType<typeof userEvent.setup>, name = PROVIDER.name) {
  const dialog = await screen.findByRole("alertdialog");
  await user.type(within(dialog).getByRole("textbox"), name);
  await user.click(within(dialog).getByRole("button", { name: "删除" }));
}

it("deletes without touching the backend by default", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  const del = vi.spyOn(api.modelGateway, "deleteProvider").mockResolvedValue(undefined as never);
  const { onDeleted } = renderDialog();
  const box = await screen.findByRole("checkbox", { name: "同时删除 OpenGent 在后端创建的 Key" });
  await waitFor(() => expect(box).not.toHaveAttribute("aria-disabled"));
  expect(box).not.toBeChecked();
  await confirm(user);
  await waitFor(() =>
    expect(del).toHaveBeenCalledWith({
      path: { provider: "mgw_napi" },
      headers: { "X-OpenGent-Tenant": "acme" },
      query: undefined,
    }),
  );
  await waitFor(() => expect(onDeleted).toHaveBeenCalled());
});

it("also deletes the keys OpenGent created when asked, and reports the result", async () => {
  const user = userEvent.setup();
  const add = vi.spyOn(toast, "add");
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  const del = vi.spyOn(api.modelGateway, "deleteProvider").mockResolvedValue({
    managed_keys: { deleted: 1, failed: 1, error_code: "version_mismatch" },
  } as never);
  renderDialog();
  const box = await screen.findByRole("checkbox", { name: "同时删除 OpenGent 在后端创建的 Key" });
  await waitFor(() => expect(box).not.toHaveAttribute("aria-disabled"));
  await user.click(box);
  await confirm(user);
  await waitFor(() =>
    expect(del).toHaveBeenCalledWith({
      path: { provider: "mgw_napi" },
      headers: { "X-OpenGent-Tenant": "acme" },
      query: { delete_managed_keys: true },
    }),
  );
  await waitFor(() =>
    expect(add).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "success",
        title: expect.stringMatching(/删除了 1 个，1 个没有删除（后端版本不是锁定版本/),
      }),
    ),
  );
});

it("disables the option when the connection cannot manage its keys", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(false) as never);
  renderDialog();
  const box = await screen.findByRole("checkbox", { name: "同时删除 OpenGent 在后端创建的 Key" });
  await waitFor(() => expect(screen.getByText(/不能删除后端的 Key/)).toBeInTheDocument());
  expect(box).toHaveAttribute("aria-disabled", "true");
});

it("has no backend option for native providers", async () => {
  const caps = vi.spyOn(api.modelGateway, "getProviderCapabilities");
  renderDialog({ ...PROVIDER, provider_kind: "native", plugin_key: "opengent" });
  await screen.findByRole("alertdialog");
  expect(screen.queryByTestId("delete-managed-keys")).not.toBeInTheDocument();
  expect(caps).not.toHaveBeenCalled();
});

it("keeps the dialog open with the error when the deletion is refused", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "deleteProvider").mockRejectedValue(
    new OpenGentApiError(409, "OPERATION_IN_PROGRESS", "in progress", {}),
  );
  renderDialog();
  const box = await screen.findByRole("checkbox", { name: "同时删除 OpenGent 在后端创建的 Key" });
  await waitFor(() => expect(box).not.toHaveAttribute("aria-disabled"));
  await user.click(box);
  await confirm(user);
  const dialog = await screen.findByRole("alertdialog");
  await waitFor(() => expect(dialog).toHaveTextContent("有推理 Key 轮换正在进行"));
});

it("previews affected route groups and reports auto-detach count on delete", async () => {
  const user = userEvent.setup();
  const add = vi.spyOn(toast, "add");
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(false) as never);
  vi.spyOn(api.modelGateway, "previewDeleteProvider").mockResolvedValue({
    provider_id: PROVIDER.id,
    affected_route_groups: [
      {
        id: "mrg_1",
        name: "Claude Sonnet",
        model_slug: "claude-sonnet",
        status: "published",
        published: true,
        will_disable: false,
        remaining_member_count: 1,
        decision_model_cleared: true,
      },
      {
        id: "mrg_2",
        name: "Claude Opus",
        model_slug: "claude-opus",
        status: "published",
        published: true,
        will_disable: true,
        remaining_member_count: 0,
        decision_model_cleared: false,
      },
    ],
    affected_policies: [],
  } as never);
  const del = vi.spyOn(api.modelGateway, "deleteProvider").mockResolvedValue(undefined as never);

  renderDialog();
  const alert = await screen.findByTestId("affected-route-groups");
  expect(alert).toHaveTextContent("将自动从 2 个路由组解绑");
  expect(alert).toHaveTextContent("Claude Sonnet");
  expect(alert).toHaveTextContent("清空判定模型");
  expect(alert).toHaveTextContent("移除成员并重新发布");
  expect(alert).toHaveTextContent("Claude Opus");
  expect(alert).toHaveTextContent("自动停用");

  await confirm(user);
  await waitFor(() => expect(del).toHaveBeenCalledTimes(1));
  await waitFor(() =>
    expect(add).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "success",
        title: "已删除，并已自动更新 2 个关联路由组",
      }),
    ),
  );
});

it("blocks delete confirmation while preview fails and allows retry", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(false) as never);
  const previewSpy = vi
    .spyOn(api.modelGateway, "previewDeleteProvider")
    .mockRejectedValueOnce(new Error("preview unavailable"))
    .mockResolvedValueOnce({
      provider_id: PROVIDER.id,
      affected_route_groups: [],
      affected_policies: [],
    } as never);
  const del = vi.spyOn(api.modelGateway, "deleteProvider").mockResolvedValue(undefined as never);

  renderDialog();
  const dialog = await screen.findByRole("alertdialog");
  await waitFor(() => expect(within(dialog).getByRole("alert")).toBeVisible());
  await user.type(within(dialog).getByRole("textbox"), PROVIDER.name);
  const deleteBtn = within(dialog).getByRole("button", { name: "删除" });
  expect(deleteBtn).toBeDisabled();
  await user.keyboard("{Enter}");
  expect(del).not.toHaveBeenCalled();

  await user.click(within(dialog).getByRole("button", { name: "重试" }));
  await waitFor(() => expect(previewSpy).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(deleteBtn).toBeEnabled());
});

it("renders server-computed cascade preview for affected route groups and policies", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(false) as never);
  vi.spyOn(api.modelGateway, "previewDeleteProvider").mockResolvedValue({
    provider_id: PROVIDER.id,
    affected_route_groups: [
      {
        id: "mrg_1",
        name: "Claude Opus",
        model_slug: "claude-opus",
        status: "published",
        published: true,
        will_disable: true,
        remaining_member_count: 0,
        decision_model_cleared: false,
      },
    ],
    affected_policies: [
      { id: "mgpol_1", name: "Prefer Primary", enabled: true, will_disable: true },
      { id: "mgpol_2", name: "Prefer Backup", enabled: true, will_disable: false },
    ],
  } as never);

  renderDialog();
  const rgAlert = await screen.findByTestId("affected-route-groups");
  expect(rgAlert).toHaveTextContent("Claude Opus");
  expect(rgAlert).toHaveTextContent("自动停用");

  const polAlert = await screen.findByTestId("affected-policies");
  expect(polAlert).toHaveTextContent("将同步清理 2 条关联策略规则");
  expect(polAlert).toHaveTextContent("Prefer Primary");
  expect(within(polAlert).getByText("动作/条件清空，自动停用")).toBeVisible();
  expect(polAlert).toHaveTextContent("Prefer Backup");
  expect(within(polAlert).getByText("移除引用")).toBeVisible();
});
