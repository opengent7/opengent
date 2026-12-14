import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { CatalogEntry, GatewayProvider, UpstreamModel } from "~/features/model-gateway/api";
import { CatalogDialog } from "~/features/model-gateway/components/CatalogDialog";

afterEach(() => vi.restoreAllMocks());

const PROVIDER: GatewayProvider = {
  id: "mgw_native",
  plugin_key: "opengent",
  conversion: "opengent",
  provider_kind: "native",
  plugin_version: "",
  name: "Anthropic 自有",
  upstream_provider: "anthropic",
  upstream_base_url: "",
  backend_version: "",
  inference_base_url: "",
  inference_key_last4: "",
  management_base_url: "",
  management_key_last4: "",
  external_scope_ref: "",
  management_scope: "none",
  management_identity: "",
  management_result: "",
  status: "active",
  allowed_project_ids: [],
  model_sync: "off",
  fetch_models: true,
  auto_disable_missing: false,
  disable_on_empty_list: false,
  notify_email: false,
  created_at: "2026-10-21T08:00:00Z",
  updated_at: "2026-10-21T08:00:00Z",
};

const ENTRY: CatalogEntry = {
  id: "mce_1",
  provider_id: PROVIDER.id,
  backend_model: "claude-sonnet-4-5",
  backend_route_ref: "",
  model_slug: "sonnet",
  display_name: "",
  protocols: ["anthropic"],
  source: "manual",
  enabled: true,
  price: { currency: "USD", input_per_mtok: "3", output_per_mtok: "15" },
  created_at: "2026-10-21T08:00:00Z",
  updated_at: "2026-10-21T08:00:00Z",
};

function setup(initial: CatalogEntry | null = null, prefill?: UpstreamModel) {
  const create = vi
    .spyOn(api.modelGateway, "createModelCatalogEntry")
    .mockResolvedValue(ENTRY as never);
  const update = vi
    .spyOn(api.modelGateway, "updateModelCatalogEntry")
    .mockResolvedValue(ENTRY as never);
  const onClose = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <CatalogDialog
        tenant="acme"
        provider={PROVIDER}
        initial={initial}
        prefill={prefill}
        onClose={onClose}
      />
    </QueryClientProvider>,
  );
  return { create, update, onClose };
}

it("requires input and output prices when a price is set and defaults to USD", async () => {
  const user = userEvent.setup();
  const { create } = setup();
  const dialog = within(await screen.findByRole("dialog"));

  await user.type(dialog.getByLabelText("后端模型"), "claude-sonnet-4-5");
  await user.type(dialog.getByLabelText("对外模型名"), "sonnet");
  await user.click(dialog.getByRole("switch", { name: "设置价格" }));
  expect(dialog.getByText("美元（USD）")).toBeVisible();
  await user.type(dialog.getByLabelText("缓存读"), "0.12345678901");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  expect(await dialog.findAllByText("设置价格时必须填写。")).toHaveLength(2);
  expect(dialog.getByText("请输入不超过 1000000 的非负数，最多 10 位小数。")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await user.type(dialog.getByLabelText("输入"), "3");
  await user.type(dialog.getByLabelText("输出"), "15");
  await user.clear(dialog.getByLabelText("缓存读"));
  await user.type(dialog.getByLabelText("缓存读"), "0.3");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  expect(create.mock.calls[0]![0].body.price).toEqual({
    currency: "USD",
    input_per_mtok: "3",
    output_per_mtok: "15",
    cache_read_per_mtok: "0.3",
  });
});

it("rejects prices above 1,000,000", async () => {
  const user = userEvent.setup();
  const { update } = setup(ENTRY);
  const dialog = within(await screen.findByRole("dialog"));

  await user.clear(dialog.getByLabelText("输出"));
  await user.type(dialog.getByLabelText("输出"), "1000001");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  expect(dialog.getByText("请输入不超过 1000000 的非负数，最多 10 位小数。")).toBeVisible();
  expect(update).not.toHaveBeenCalled();
});

it("clears an existing price when the price switch is turned off", async () => {
  const user = userEvent.setup();
  const { update } = setup(ENTRY);
  const dialog = within(await screen.findByRole("dialog"));

  expect(dialog.getByText("美元（USD）")).toBeVisible();
  await user.click(dialog.getByRole("switch", { name: "设置价格" }));
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
  const body = update.mock.calls[0]![0].body;
  expect(body.clear_price).toBe(true);
  expect(body.price).toBeUndefined();
});

it("fills the backend model, display name and context length from an upstream model", async () => {
  const user = userEvent.setup();
  const { create } = setup();
  const list = vi.spyOn(api.modelGateway, "listProviderUpstreamModels").mockResolvedValue({
    items: [
      { id: "claude-sonnet-5", display_name: "Claude Sonnet 5", context_tokens: 200000 },
      { id: "claude-haiku-5" },
    ],
    truncated: false,
    checked_at: "2026-10-22T08:00:00Z",
  });
  const dialog = within(await screen.findByRole("dialog"));

  await user.type(dialog.getByLabelText("显示名称"), "我的 Sonnet");
  await user.click(dialog.getByRole("button", { name: "从上游获取" }));
  expect(list).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { provider: "mgw_native" },
  });
  const models = within(await dialog.findByRole("list", { name: "上游模型" }));
  expect(dialog.getByText("上游有 2 个模型，选择一个填入后端模型")).toBeVisible();
  await user.click(models.getByRole("button", { name: /claude-sonnet-5/ }));

  expect(dialog.getByLabelText("后端模型")).toHaveValue("claude-sonnet-5");
  expect(dialog.getByLabelText("显示名称")).toHaveValue("我的 Sonnet");
  expect(dialog.getByLabelText("上下文长度")).toHaveValue("200000");
  expect(dialog.queryByRole("list", { name: "上游模型" })).toBeNull();

  await user.type(dialog.getByLabelText("对外模型名"), "sonnet");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  expect(create.mock.calls[0]![0].body).toMatchObject({
    backend_model: "claude-sonnet-5",
    display_name: "我的 Sonnet",
    context_tokens: 200000,
  });
});

it("allows editing backend_model, backend_route_ref and picking upstream models in edit mode", async () => {
  const user = userEvent.setup();
  const extProvider: GatewayProvider = {
    ...PROVIDER,
    id: "mgw_ext",
    plugin_key: "new-api",
    provider_kind: "external_connector",
    upstream_provider: "",
    inference_base_url: "https://newapi.example.com",
  };
  const extEntry: CatalogEntry = {
    ...ENTRY,
    provider_id: extProvider.id,
    backend_route_ref: "group-a",
  };
  const update = vi
    .spyOn(api.modelGateway, "updateModelCatalogEntry")
    .mockResolvedValue(extEntry as never);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <CatalogDialog tenant="acme" provider={extProvider} initial={extEntry} onClose={vi.fn()} />
    </QueryClientProvider>,
  );
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByRole("button", { name: "从上游获取" })).toBeVisible();
  const backendInput = dialog.getByLabelText("后端模型");
  const routeRefInput = dialog.getByLabelText("后端分组 / 通道");
  expect(backendInput).toBeEnabled();
  expect(routeRefInput).toBeEnabled();

  await user.clear(backendInput);
  await user.type(backendInput, "claude-sonnet-5");
  await user.clear(routeRefInput);
  await user.type(routeRefInput, "group-b");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
  expect(update.mock.calls[0]![0].body).toMatchObject({
    backend_model: "claude-sonnet-5",
    backend_route_ref: "group-b",
  });
});

it("prefills an upstream model listed by model sync and still needs confirmation", async () => {
  const user = userEvent.setup();
  const { create } = setup(null, {
    id: "claude-opus-5",
    display_name: "Claude Opus 5",
    context_tokens: 200000,
  });
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByLabelText("后端模型")).toHaveValue("claude-opus-5");
  expect(dialog.getByLabelText("对外模型名")).toHaveValue("claude-opus-5");
  expect(dialog.getByLabelText("显示名称")).toHaveValue("Claude Opus 5");
  expect(dialog.getByLabelText("上下文长度")).toHaveValue("200000");
  expect(create).not.toHaveBeenCalled();
  await user.clear(dialog.getByLabelText("对外模型名"));
  await user.type(dialog.getByLabelText("对外模型名"), "opus");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  expect(create.mock.calls[0]![0].body).toEqual(
    expect.objectContaining({ backend_model: "claude-opus-5", model_slug: "opus" }),
  );
});

it("preselects chat when a legacy anthropic provider explicitly sets base_api=chat", async () => {
  const user = userEvent.setup();
  const create = vi
    .spyOn(api.modelGateway, "createModelCatalogEntry")
    .mockResolvedValue(ENTRY as never);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <CatalogDialog
        tenant="acme"
        provider={{ ...PROVIDER, base_api: "chat" }}
        initial={null}
        onClose={vi.fn()}
      />
    </QueryClientProvider>,
  );
  const dialog = within(await screen.findByRole("dialog"));
  await user.type(dialog.getByLabelText("后端模型"), "claude-sonnet-4-5");
  await user.type(dialog.getByLabelText("对外模型名"), "sonnet");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  expect(create.mock.calls[0]![0].body.protocols).toEqual(["chat"]);
});
