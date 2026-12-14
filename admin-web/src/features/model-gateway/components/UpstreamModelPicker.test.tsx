import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import type { GatewayProvider, UpstreamModel } from "~/features/model-gateway/api";
import { UpstreamModelPicker } from "~/features/model-gateway/components/UpstreamModelPicker";

afterEach(() => vi.restoreAllMocks());

const CPA: GatewayProvider = {
  id: "mgw_cpa",
  plugin_key: "cliproxyapi",
  conversion: "opengent",
  provider_kind: "external_connector",
  plugin_version: "",
  name: "CLIProxy 研发",
  upstream_provider: "",
  upstream_base_url: "",
  backend_version: "v8.0.36",
  inference_base_url: "https://cpa.example.com",
  inference_key_last4: "-key",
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

function setup(result: () => Promise<unknown>) {
  const list = vi
    .spyOn(api.modelGateway, "listProviderUpstreamModels")
    .mockImplementation(result as typeof api.modelGateway.listProviderUpstreamModels);
  const add = vi.spyOn(toast, "add");
  const onPick = vi.fn<(m: UpstreamModel) => void>();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <UpstreamModelPicker tenant="acme" provider={CPA} onPick={onPick} />
    </QueryClientProvider>,
  );
  return { list, add, onPick };
}

it("filters the upstream models and notes a truncated list", async () => {
  const user = userEvent.setup();
  const { onPick } = setup(async () => ({
    items: [{ id: "cpa-claude", display_name: "Claude" }, { id: "cpa-gpt" }],
    truncated: true,
    checked_at: "2026-10-22T08:00:00Z",
  }));
  await user.click(screen.getByRole("button", { name: "从上游获取" }));
  const list = await screen.findByRole("list", { name: "上游模型" });
  expect(screen.getByText("上游模型较多，只列出前 2 个；没有列出的可以直接输入。")).toBeVisible();

  await user.type(screen.getByLabelText("筛选模型"), "gpt");
  expect(within(list).queryByText("cpa-claude")).toBeNull();
  await user.type(screen.getByLabelText("筛选模型"), "-none");
  expect(within(list).getByText("没有匹配的模型")).toBeVisible();
  await user.clear(screen.getByLabelText("筛选模型"));
  await user.type(screen.getByLabelText("筛选模型"), "claude");
  await user.click(within(list).getByRole("button", { name: /cpa-claude/ }));
  expect(onPick).toHaveBeenCalledWith({ id: "cpa-claude", display_name: "Claude" });
});

it("shows the failure class when the upstream rejects the credential", async () => {
  const user = userEvent.setup();
  const { onPick } = setup(async () => ({
    items: [],
    truncated: false,
    error_class: "auth",
    checked_at: "2026-10-22T08:00:00Z",
  }));
  await user.click(screen.getByRole("button", { name: "从上游获取" }));
  expect(await screen.findByText("无法获取上游模型")).toBeVisible();
  expect(screen.getByRole("status")).toHaveTextContent(
    "凭据被拒绝（401 / 403），请检查 Key 是否有效",
  );
  expect(screen.queryByRole("list")).toBeNull();
  expect(onPick).not.toHaveBeenCalled();
});

it("says so when the upstream has no models", async () => {
  const user = userEvent.setup();
  setup(async () => ({ items: [], truncated: false, checked_at: "2026-10-22T08:00:00Z" }));
  await user.click(screen.getByRole("button", { name: "从上游获取" }));
  expect(await screen.findByRole("status")).toHaveTextContent("上游没有返回模型。");
});

it("explains UNAVAILABLE when the model gateway cannot fetch the models", async () => {
  const user = userEvent.setup();
  const { add } = setup(async () => {
    throw new OpenGentApiError(503, "UNAVAILABLE", "untrusted message", {}, "req_1");
  });
  await user.click(screen.getByRole("button", { name: "从上游获取" }));
  await waitFor(() =>
    expect(add).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "error",
        title: "部署未开启模型网关，或 Gateway 暂时不可达，无法获取上游模型。",
        description: "请求 ID：req_1",
      }),
    ),
  );
  expect(screen.queryByTestId("upstream-models")).toBeNull();
});
