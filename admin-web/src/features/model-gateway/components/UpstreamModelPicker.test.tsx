import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import type { UpstreamModel } from "~/features/model-gateway/api";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { UpstreamModelPicker } from "~/features/model-gateway/components/UpstreamModelPicker";

afterEach(() => vi.restoreAllMocks());

const CPA = makeGatewayProvider({
  id: "mgw_cpa",
  plugin_key: "cliproxyapi",
  provider_kind: "external_connector",
  name: "CLIProxy 研发",
  upstream_provider: "",
  backend_version: "v8.0.36",
  inference_base_url: "https://cpa.example.com",
  inference_key_last4: "-key",
});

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
  expect(screen.getByText("只列出前 2 个模型，其他模型可以直接输入。")).toBeVisible();

  await fillInput(user, screen.getByLabelText("筛选模型"), "gpt");
  expect(within(list).queryByText("cpa-claude")).toBeNull();
  await fillInput(user, screen.getByLabelText("筛选模型"), "-none");
  expect(within(list).getByText("没有匹配的模型")).toBeVisible();
  await user.clear(screen.getByLabelText("筛选模型"));
  await fillInput(user, screen.getByLabelText("筛选模型"), "claude");
  await user.click(within(list).getByRole("button", { name: /cpa-claude/ }));
  expect(onPick).toHaveBeenCalledWith({ id: "cpa-claude", display_name: "Claude" });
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
        title: "模型网关未开启或无法连接，暂时不能获取上游模型。",
        description: "请求 ID：req_1",
      }),
    ),
  );
  expect(screen.queryByTestId("upstream-models")).toBeNull();
});

it("renders 60 models without capping and caps 5,000 models with refine hint, show more, and deferred search", async () => {
  const user = userEvent.setup();
  const makeItems = (count: number) =>
    Array.from({ length: count }, (_, i) => ({
      id: `upstream-model-${String(i).padStart(4, "0")}`,
      display_name: `Upstream ${i}`,
    }));

  const { onPick } = setup(async () => ({
    items: makeItems(60),
    truncated: false,
    checked_at: "2026-10-22T08:00:00Z",
  }));
  await user.click(screen.getByRole("button", { name: "从上游获取" }));
  const smallList = await screen.findByRole("list", { name: "上游模型" });
  expect(within(smallList).getAllByRole("listitem")).toHaveLength(60);
  expect(screen.queryByRole("button", { name: "显示更多" })).toBeNull();
  expect(onPick).not.toHaveBeenCalled();

  vi.restoreAllMocks();
  const big = setup(async () => ({
    items: makeItems(5000),
    truncated: false,
    checked_at: "2026-10-22T08:00:00Z",
  }));
  const fetchButtons = screen.getAllByRole("button", { name: "从上游获取" });
  await user.click(fetchButtons[fetchButtons.length - 1]!);
  const lists = await screen.findAllByRole("list", { name: "上游模型" });
  const bigList = lists[lists.length - 1]!;
  expect(within(bigList).getAllByRole("listitem")).toHaveLength(60);
  expect(screen.getByText(/仅显示前 60 \/ 5000 个结果/)).toBeVisible();

  await user.click(screen.getByRole("button", { name: "显示更多" }));
  expect(within(bigList).getAllByRole("listitem")).toHaveLength(120);
  expect(screen.getByText(/仅显示前 120 \/ 5000 个结果/)).toBeVisible();

  const filters = screen.getAllByLabelText("筛选模型");
  await fillInput(user, filters[filters.length - 1]!, "4999");
  await waitFor(() => expect(within(bigList).getAllByRole("listitem")).toHaveLength(1));
  await user.click(within(bigList).getByRole("button", { name: /upstream-model-4999/ }));
  expect(big.onPick).toHaveBeenCalledWith({
    id: "upstream-model-4999",
    display_name: "Upstream 4999",
  });
});
