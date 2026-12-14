import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import type { CatalogEntry, GatewayProvider, ModelSync } from "~/features/model-gateway/api";
import { CatalogTable } from "~/features/model-gateway/components/CatalogTable";
import { ModelSyncCard } from "~/features/model-gateway/components/ModelSyncCard";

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
  model_sync: "on",
  fetch_models: true,
  auto_disable_missing: true,
  disable_on_empty_list: false,
  notify_email: false,
  last_synced_at: "2026-10-23T08:00:00Z",
  last_sync_result: "ok",
  created_at: "2026-10-21T08:00:00Z",
  updated_at: "2026-10-21T08:00:00Z",
};

const STATE: ModelSync = {
  model_sync: "on",
  auto_disable_missing: true,
  disable_on_empty_list: false,
  notify_email: false,
  last_synced_at: "2026-10-23T08:00:00Z",
  result: "ok",
  models_checked_at: "2026-10-23T08:00:00Z",
  truncated: false,
  addable: [
    { id: "claude-opus-5", display_name: "Claude Opus 5", context_tokens: 200000 },
    { id: "claude-haiku-5" },
  ],
};

function client() {
  return new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
}

function setup(state: ModelSync = STATE) {
  const get = vi.spyOn(api.modelGateway, "getProviderModelSync").mockResolvedValue(state as never);
  const onAdd = vi.fn();
  render(
    <QueryClientProvider client={client()}>
      <ModelSyncCard tenant="acme" provider={PROVIDER} onAdd={onAdd} />
    </QueryClientProvider>,
  );
  return { get, onAdd };
}

it("shows the last sync and the upstream models missing from the catalog", async () => {
  const user = userEvent.setup();
  const { get, onAdd } = setup();
  expect(await screen.findByTestId("model-sync-last")).toHaveTextContent("成功");
  expect(get).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { provider: "mgw_native" },
  });
  expect(screen.getByText("定期同步已开启、上游下线自动停用")).toBeInTheDocument();
  const list = screen.getByRole("list", { name: "上游有、目录中没有的模型" });
  expect(within(list).getAllByRole("listitem")).toHaveLength(2);
  expect(within(list).getByText("Claude Opus 5 · 上下文 200,000")).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "添加 claude-opus-5 到模型目录" }));
  expect(onAdd).toHaveBeenCalledWith(STATE.addable[0]);
});

it("shows the failure class of the last sync and when nothing was read yet", async () => {
  setup({
    model_sync: "off",
    auto_disable_missing: false,
    disable_on_empty_list: false,
    notify_email: false,
    last_synced_at: "2026-10-23T08:00:00Z",
    result: "gateway_unavailable",
    truncated: false,
    addable: [],
  });
  expect(await screen.findByTestId("model-sync-last")).toHaveTextContent("Gateway 不可达");
  expect(screen.getByText("同步成功后在这里列出上游新增的模型。")).toBeInTheDocument();
  expect(screen.queryByRole("list")).toBeNull();
});

it("syncs now and reports what changed", async () => {
  const user = userEvent.setup();
  setup();
  const sync = vi.spyOn(api.modelGateway, "syncProviderModels").mockResolvedValue({
    ...STATE,
    disabled_entries: [{ id: "mce_1", backend_model: "claude-sonnet-4", model_slug: "sonnet-4" }],
  } as never);
  const add = vi.spyOn(toast, "add");
  await user.click(await screen.findByRole("button", { name: "立即同步" }));
  expect(sync).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { provider: "mgw_native" },
  });
  await waitFor(() =>
    expect(add).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "success",
        title: "Anthropic 自有：同步完成",
        description: "2 个模型可添加，自动停用 1 个条目。",
      }),
    ),
  );
});

it("reports a failed sync with its class", async () => {
  const user = userEvent.setup();
  setup();
  vi.spyOn(api.modelGateway, "syncProviderModels").mockResolvedValue({
    ...STATE,
    result: "auth",
    disabled_entries: [],
  } as never);
  const add = vi.spyOn(toast, "add");
  await user.click(await screen.findByRole("button", { name: "立即同步" }));
  await waitFor(() =>
    expect(add).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "error",
        title: "Anthropic 自有：同步未成功",
        description: "凭据被拒绝（401 / 403），请检查 Key 是否有效",
      }),
    ),
  );
});

it("shows why a catalog entry was disabled automatically", async () => {
  const entry: CatalogEntry = {
    id: "mce_1",
    provider_id: PROVIDER.id,
    backend_model: "claude-sonnet-4",
    backend_route_ref: "",
    model_slug: "sonnet-4",
    display_name: "",
    protocols: ["anthropic"],
    source: "manual",
    enabled: false,
    disabled_reason: "upstream_missing",
    disabled_at: "2026-10-23T08:00:00Z",
    created_at: "2026-10-21T08:00:00Z",
    updated_at: "2026-10-23T08:00:00Z",
  };
  vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({
    items: [entry, { ...entry, id: "mce_2", model_slug: "manual", disabled_reason: undefined }],
  } as never);
  render(
    <QueryClientProvider client={client()}>
      <CatalogTable tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
  const reasons = await screen.findAllByTestId("catalog-disabled-reason");
  expect(reasons).toHaveLength(1);
  expect(reasons[0]).toHaveTextContent("上游已下线，自动停用于");
});
