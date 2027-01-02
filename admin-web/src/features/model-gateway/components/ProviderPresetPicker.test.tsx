import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { CatalogEntry, GatewayPreset } from "~/features/model-gateway/api";
import {
  type ProviderEditorDuplicate,
  ProviderEditorSheet,
} from "~/features/model-gateway/components/ProviderEditorSheet";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { fillInput, renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const SAMPLE_PRESETS: GatewayPreset[] = [
  {
    id: "anthropic",
    name: "Anthropic",
    category: "vendor",
    upstream_provider: "anthropic",
    base_api: "anthropic",
    anthropic_base_url: "https://api.anthropic.com",
    fetch_models: true,
    note: "Claude Messages API",
    website_url: "https://console.anthropic.com",
    keys_url: "https://console.anthropic.com/settings/keys",
  },
  {
    id: "volcengine",
    name: "Volcengine Ark",
    short_name: "火山方舟",
    category: "vendor",
    upstream_provider: "openai_compatible",
    base_api: "chat",
    chat_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
    responses_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
    anthropic_base_url: "https://ark.cn-beijing.volces.com/api/coding",
    fetch_models: false,
    note: "Coding Plan · Pay as you go",
    website_url: "https://www.volcengine.com/docs/82379/1925114",
    keys_url: "https://ark.volcengine.com/region:cn-beijing/apikey",
    region_label: "plan",
    recommended_models: ["ark-code-latest", "doubao-seed-2.1-pro"],
    regions: [
      {
        id: "coding",
        name: "Coding Plan",
        chat_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
        responses_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
        anthropic_base_url: "https://ark.cn-beijing.volces.com/api/coding",
        fetch_models: false,
        recommended_models: ["ark-code-latest", "doubao-seed-2.1-pro"],
      },
      {
        id: "api",
        name: "Pay as you go",
        chat_base_url: "https://ark.cn-beijing.volces.com/api/v3",
        responses_base_url: "https://ark.cn-beijing.volces.com/api/v3",
        fetch_models: true,
      },
    ],
  },
  {
    id: "openrouter",
    name: "OpenRouter",
    category: "relay",
    upstream_provider: "openai_compatible",
    base_api: "chat",
    chat_base_url: "https://openrouter.ai/api/v1",
    anthropic_base_url: "https://openrouter.ai/api",
    fetch_models: true,
    note: "Multi-vendor aggregator",
    website_url: "https://openrouter.ai",
    keys_url: "https://openrouter.ai/keys",
  },
];

const CREATED_PROVIDER = makeGatewayProvider({
  id: "mgw_preset",
  name: "Volcengine Ark",
  upstream_provider: "openai_compatible",
  base_api: "chat",
  chat_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
  responses_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
  anthropic_base_url: "https://ark.cn-beijing.volces.com/api/coding",
  fetch_models: false,
  created_at: "2026-12-05T10:00:00Z",
  updated_at: "2026-12-05T10:00:00Z",
});

function makeDuplicate(
  over: Partial<ProviderEditorDuplicate> & Pick<ProviderEditorDuplicate, "name">,
): ProviderEditorDuplicate {
  return {
    baseApi: "chat",
    chatBaseUrl: "",
    responsesBaseUrl: "",
    anthropicBaseUrl: "",
    modelsUrl: "",
    authHeader: "",
    fetchModels: true,
    allowedProjectIds: [],
    effortRounding: "inherit",
    models: [],
    ...over,
  };
}

function makeCatalogEntry(
  over: Partial<CatalogEntry> &
    Pick<CatalogEntry, "id" | "provider_id" | "backend_model" | "protocols">,
): CatalogEntry {
  return {
    backend_route_ref: "",
    model_slug: over.backend_model,
    display_name: over.backend_model,
    source: "manual",
    enabled: true,
    created_at: "2026-12-05T08:00:00Z",
    updated_at: "2026-12-05T08:00:00Z",
    ...over,
  };
}

function renderSheet(props: Partial<Parameters<typeof ProviderEditorSheet>[0]> = {}) {
  return renderWithQueryClient(
    <ProviderEditorSheet tenant="acme" initial={null} onClose={vi.fn()} {...props} />,
  );
}

async function fillText(
  user: ReturnType<typeof userEvent.setup>,
  element: HTMLElement,
  value: string,
) {
  await user.click(element);
  await user.paste(value);
}

function mockEditDeps(catalogItems: CatalogEntry[] = []) {
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
  return vi
    .spyOn(api.modelGateway, "listModelCatalogEntries")
    .mockResolvedValue({ items: catalogItems });
}

function setup() {
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listPresets").mockResolvedValue({ items: SAMPLE_PRESETS });
  const create = vi.spyOn(api.modelGateway, "createProvider").mockResolvedValue(CREATED_PROVIDER);
  const onClose = vi.fn();
  const renderResult = renderSheet({ onClose });
  return { ...renderResult, create, onClose };
}

describe("ProviderPresetPicker inside ProviderEditorSheet", () => {
  it("filters presets by category/search, pre-fills plan URLs & recommended models, and switches regions cleanly", async () => {
    const user = userEvent.setup();
    const { create } = setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    expect(within(picker).getByRole("button", { name: /Anthropic/ })).toBeInTheDocument();
    expect(within(picker).getByRole("button", { name: /火山方舟/ })).toBeInTheDocument();
    expect(within(picker).getByRole("button", { name: /OpenRouter/ })).toBeInTheDocument();

    await user.click(within(picker).getByRole("button", { name: "聚合中转" }));
    expect(within(picker).queryByRole("button", { name: /Anthropic/ })).not.toBeInTheDocument();
    expect(within(picker).getByRole("button", { name: /OpenRouter/ })).toBeInTheDocument();

    await user.click(within(picker).getByRole("button", { name: "全部" }));
    await fillInput(user, within(picker).getByPlaceholderText("搜索厂商或中转站…"), "volc");
    expect(within(picker).getByRole("button", { name: /火山方舟/ })).toBeInTheDocument();
    expect(within(picker).queryByRole("button", { name: /OpenRouter/ })).not.toBeInTheDocument();

    await user.click(within(picker).getByRole("button", { name: /火山方舟/ }));
    expect(screen.getByLabelText("名称")).toHaveValue("Volcengine Ark");
    expect(screen.getByLabelText("Base URL")).toHaveValue(
      "https://ark.cn-beijing.volces.com/api/coding/v3",
    );
    expect(within(picker).getByText(/已填入 2 个该套餐推荐的模型/)).toBeInTheDocument();
    expect(within(picker).getByRole("link", { name: /获取 API Key/ })).toHaveAttribute(
      "href",
      "https://ark.volcengine.com/region:cn-beijing/apikey",
    );

    await user.click(within(picker).getByRole("button", { name: "Pay as you go" }));
    expect(screen.getByLabelText("Base URL")).toHaveValue(
      "https://ark.cn-beijing.volces.com/api/v3",
    );
    expect(within(picker).queryByText(/已填入 2 个该套餐推荐的模型/)).not.toBeInTheDocument();

    await user.click(within(picker).getByRole("button", { name: "Coding Plan" }));
    await fillText(user, screen.getByLabelText("API Key 1"), "sk-volc-test-123456");
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({
        name: "Volcengine Ark",
        upstream_provider: "openai_compatible",
        base_api: "chat",
        chat_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
        responses_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
        anthropic_base_url: "https://ark.cn-beijing.volces.com/api/coding",
        fetch_models: false,
        models: expect.arrayContaining([
          expect.objectContaining({
            backend_model: "ark-code-latest",
            protocols: ["chat", "responses", "anthropic"],
          }),
          expect.objectContaining({
            backend_model: "doubao-seed-2.1-pro",
            protocols: ["chat", "responses", "anthropic"],
          }),
        ]),
      }),
    });
  });

  it("clears official upstream_provider when user manually edits a preset URL", async () => {
    const user = userEvent.setup();
    const { create } = setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /Anthropic/ }));
    expect(screen.getByLabelText("Base URL")).toHaveValue("https://api.anthropic.com");

    const urlInput = screen.getByLabelText("Base URL");
    await user.clear(urlInput);
    await fillText(user, urlInput, "https://relay.example.com");
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    const call = create.mock.calls[0]?.[0];
    expect(call?.body.upstream_provider).toBeUndefined();
    expect(call?.body.anthropic_base_url).toBe("https://relay.example.com");
  });

  it("clears draft API keys when switching presets, switching plans, or changing destination origin (P1-1)", async () => {
    const user = userEvent.setup();
    const { create } = setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /Anthropic/ }));
    const keyInput = screen.getByLabelText("API Key 1");
    await fillText(user, keyInput, "sk-ant-SECRET-MUST-NOT-LEAK");
    expect(keyInput).toHaveValue("sk-ant-SECRET-MUST-NOT-LEAK");

    await user.click(within(picker).getByRole("button", { name: /OpenRouter/ }));
    expect(screen.getByLabelText("API Key 1")).toHaveValue("");

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    const createBody = create.mock.calls[0]?.[0]?.body;
    expect(createBody?.chat_base_url).toBe("https://openrouter.ai/api/v1");
    expect(createBody?.accounts ?? []).toEqual([]);
  });

  it("ignores stale in-flight fetchUpstreamModels responses after switching presets (P2-5)", async () => {
    const user = userEvent.setup();
    let resolveAnthropicFetch!: (val: {
      items: { id: string; display_name?: string }[];
      truncated: boolean;
      checked_at: string;
    }) => void;
    const fetchSpy = vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveAnthropicFetch = resolve;
        }),
    );
    setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /Anthropic/ }));
    await user.click(screen.getByRole("button", { name: "获取模型列表" }));
    await waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(1));

    await user.click(within(picker).getByRole("button", { name: /OpenRouter/ }));

    await act(async () => {
      resolveAnthropicFetch({
        items: [{ id: "claude-stale-from-anthropic" }],
        truncated: false,
        checked_at: "2026-12-05T10:00:00Z",
      });
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    expect(screen.queryByText("claude-stale-from-anthropic")).not.toBeInTheDocument();
  });

  it("disables Fetch Models and passes fetch_models=false + recommended model candidates on detect when preset sets fetch_models=false (P2-6)", async () => {
    const user = userEvent.setup();
    const detectSpy = vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
      results: [
        {
          protocol: "chat",
          base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
          ok: true,
          latency_ms: 120,
          model: "ark-code-latest",
        },
      ],
      checked_at: "2026-12-05T10:00:00Z",
    });
    setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /火山方舟/ }));

    expect(screen.getByRole("button", { name: "获取模型列表" })).toBeDisabled();
    expect(screen.getByText(/已关闭模型列表获取/)).toBeInTheDocument();

    await fillText(user, screen.getByLabelText("API Key 1"), "sk-volc-probe-key");
    await user.click(screen.getByRole("button", { name: "检测协议" }));

    await waitFor(() => expect(detectSpy).toHaveBeenCalledTimes(1));
    expect(detectSpy).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({
        fetch_models: false,
        model: undefined,
        models: ["ark-code-latest", "doubao-seed-2.1-pro"],
      }),
    });
  });

  it("clears draft API key on Models-URL-first origin change, clear-and-replace, and multi-origin fallback exposure (P1-1)", async () => {
    const user = userEvent.setup();
    setup();
    await screen.findByTestId("provider-preset-picker");

    await user.click(screen.getByRole("button", { name: /更多端点/ }));
    const modelsInput = screen.getByLabelText("模型列表地址");
    await fillText(user, modelsInput, "https://alpha.example.com/v1/models");
    const keyInput = screen.getByLabelText("API Key 1");
    await fillText(user, keyInput, "sk-models-first-dummy");
    expect(keyInput).toHaveValue("sk-models-first-dummy");

    await user.clear(modelsInput);
    await fillText(user, modelsInput, "https://beta.example.com/v1/models");
    expect(keyInput).toHaveValue("");

    const baseUrlInput = screen.getByLabelText("Base URL");
    await fillText(user, baseUrlInput, "https://gamma.example.com/v1");
    await fillText(user, keyInput, "sk-multi-origin-dummy");
    expect(keyInput).toHaveValue("sk-multi-origin-dummy");

    await user.clear(modelsInput);
    expect(keyInput).toHaveValue("");
  });

  it("drops stale fetchUpstreamModels success and error responses after switching protocol tabs (P2-5)", async () => {
    const user = userEvent.setup();
    let resolveChatFetch!: (val: {
      items: { id: string; display_name?: string }[];
      truncated: boolean;
      checked_at: string;
    }) => void;
    let rejectAnthFetch!: (err: Error) => void;
    let callCount = 0;
    const fetchSpy = vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockImplementation(() => {
      callCount += 1;
      if (callCount === 1) {
        return new Promise((resolve) => {
          resolveChatFetch = resolve;
        });
      }
      return new Promise((_, reject) => {
        rejectAnthFetch = reject;
      });
    });
    setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /OpenRouter/ }));
    await user.click(screen.getByRole("button", { name: "获取模型列表" }));
    await waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(1));

    await user.click(screen.getByRole("button", { name: "Anthropic 兼容" }));

    await act(async () => {
      resolveChatFetch({
        items: [{ id: "chat-only-stale-model" }],
        truncated: false,
        checked_at: "2026-12-05T10:00:00Z",
      });
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    expect(screen.queryByText("chat-only-stale-model")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "获取模型列表" }));
    await waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(2));
    await user.click(screen.getByRole("button", { name: "OpenAI 兼容" }));
    await act(async () => {
      rejectAnthFetch(new Error("stale anthropic failure"));
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("clears draft API key when moving from manual same-origin URL into a preset, switching plans, or clearing preset (P2-1)", async () => {
    const user = userEvent.setup();
    setup();
    const picker = await screen.findByTestId("provider-preset-picker");

    const baseUrlInput = screen.getByLabelText("Base URL");
    await fillText(user, baseUrlInput, "https://ark.cn-beijing.volces.com/api/v3");
    const keyInput = screen.getByLabelText("API Key 1");
    await fillText(user, keyInput, "sk-manual-same-origin");
    expect(keyInput).toHaveValue("sk-manual-same-origin");

    await user.click(within(picker).getByRole("button", { name: /火山方舟/ }));
    expect(keyInput).toHaveValue("");

    await fillText(user, keyInput, "sk-coding-plan-key");
    expect(keyInput).toHaveValue("sk-coding-plan-key");
    await user.click(within(picker).getByRole("button", { name: "Pay as you go" }));
    expect(keyInput).toHaveValue("");

    await fillText(user, keyInput, "sk-payg-key");
    expect(keyInput).toHaveValue("sk-payg-key");
    await user.click(within(picker).getByRole("button", { name: "取消预设" }));
    expect(keyInput).toHaveValue("");
  });

  it("preserves the discovering protocol (chat) on saved models even after switching to Anthropic tab (P2-4)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
      items: [{ id: "openai/gpt-5" }],
      truncated: false,
      checked_at: "2026-12-05T10:00:00Z",
    });
    const { create } = setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /OpenRouter/ }));
    await user.click(screen.getByRole("button", { name: "获取模型列表" }));

    const modelChip = await screen.findByRole("button", { name: /openai\/gpt-5/ });
    await user.click(modelChip);

    await user.click(screen.getByRole("button", { name: "Anthropic 兼容" }));
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({
        models: [
          expect.objectContaining({
            backend_model: "openai/gpt-5",
            protocols: ["chat"],
          }),
        ],
      }),
    });
  });

  it("clears preset auto-selected models when switching to a manual URL while preserving manually added models (P2-3)", async () => {
    const user = userEvent.setup();
    const { create } = setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /火山方舟/ }));
    expect(screen.getByText("ark-code-latest")).toBeInTheDocument();

    const manualModelInput = screen.getByPlaceholderText("添加模型 ID...");
    await user.type(manualModelInput, "my-explicit-model{Enter}");
    expect(screen.getByText("my-explicit-model")).toBeInTheDocument();

    const baseUrlInput = screen.getByLabelText("Base URL");
    await user.clear(baseUrlInput);
    await fillText(user, baseUrlInput, "https://api.other-vendor.example/v1");
    expect(screen.queryByText("ark-code-latest")).not.toBeInTheDocument();
    expect(screen.queryByText("doubao-seed-2.1-pro")).not.toBeInTheDocument();
    expect(screen.getByText("my-explicit-model")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({
        models: [
          expect.objectContaining({
            backend_model: "my-explicit-model",
          }),
        ],
      }),
    });
  });

  it("drops discovered Anthropic models when switching an Anthropic-only preset to OpenAI-compatible tab (P2-2)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
      items: [{ id: "claude-sonnet-5" }],
      truncated: false,
      checked_at: "2026-12-05T10:00:00Z",
    });
    const { create } = setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /Anthropic/ }));
    await user.click(screen.getByRole("button", { name: "获取模型列表" }));

    const modelChip = await screen.findByRole("button", { name: /claude-sonnet-5/ });
    await user.click(modelChip);
    expect(screen.getByText("已选 1 个")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "OpenAI 兼容" }));
    expect(screen.queryByRole("button", { name: /claude-sonnet-5/ })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    const submitted = create.mock.calls[0]?.[0]?.body;
    expect(submitted?.anthropic_base_url).toBeUndefined();
    expect(submitted?.chat_base_url).toBeTruthy();
    expect(submitted?.models).toBeUndefined();
  });

  it("drops discovered models when replacing Provider A URL with Provider B while keeping models whose endpoint stays intact (P2-2)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
      items: [{ id: "vendor-a-model" }],
      truncated: false,
      checked_at: "2026-12-05T10:00:00Z",
    });
    const { create } = setup();

    await fillText(user, screen.getByLabelText("名称"), "Custom Vendor");
    const baseUrlInput = screen.getByLabelText("Base URL");
    await fillText(user, baseUrlInput, "https://vendor-a.example.com/v1");
    await user.click(screen.getByRole("button", { name: "获取模型列表" }));
    const chipA = await screen.findByRole("button", { name: /vendor-a-model/ });
    await user.click(chipA);
    expect(screen.getByText("已选 1 个")).toBeInTheDocument();

    await user.clear(baseUrlInput);
    await fillText(user, baseUrlInput, "https://vendor-b.example.com/v1");
    expect(screen.queryByRole("button", { name: /vendor-a-model/ })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body?.chat_base_url).toBe("https://vendor-b.example.com/v1");
    expect(create.mock.calls[0]?.[0]?.body?.models).toBeUndefined();
  });

  it("keeps discovered chat models when only an unrelated sibling protocol URL is removed (P2-2)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
      items: [{ id: "openai/gpt-5" }],
      truncated: false,
      checked_at: "2026-12-05T10:00:00Z",
    });
    const { create } = setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /OpenRouter/ }));
    await user.click(screen.getByRole("button", { name: "获取模型列表" }));

    const chip = await screen.findByRole("button", { name: /openai\/gpt-5/ });
    await user.click(chip);
    expect(screen.getByText("已选 1 个")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Anthropic 兼容" }));
    const baseUrlInput = screen.getByLabelText("Base URL");
    await user.clear(baseUrlInput);

    expect(screen.getByRole("button", { name: /openai\/gpt-5/ })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body?.base_api).toBe("chat");
    expect(create.mock.calls[0]?.[0]?.body?.chat_base_url).toBe("https://openrouter.ai/api/v1");
    expect(create.mock.calls[0]?.[0]?.body?.anthropic_base_url).toBeUndefined();
    expect(create.mock.calls[0]?.[0]?.body?.models).toEqual([
      expect.objectContaining({
        backend_model: "openai/gpt-5",
        protocols: ["chat"],
      }),
    ]);
  });

  it("sends explicit empty models_url when clearing a saved models_url before re-fetching in edit mode (v10 P2-1)", async () => {
    const user = userEvent.setup();
    mockEditDeps();
    const fetchSpy = vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
      items: [{ id: "default-catalog-model" }],
      truncated: false,
      checked_at: "2026-12-05T10:00:00Z",
    });
    renderSheet({
      initial: {
        ...CREATED_PROVIDER,
        fetch_models: true,
        chat_base_url: "https://api.example.com/v1",
        responses_base_url: "",
        anthropic_base_url: "",
        models_url: "https://api.example.com/v1/custom-list",
      },
    });

    const modelsUrlInput = await screen.findByDisplayValue(
      "https://api.example.com/v1/custom-list",
    );
    await user.clear(modelsUrlInput);
    await user.click(screen.getByRole("button", { name: "获取模型列表" }));

    await waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(1));
    expect(fetchSpy).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({
        provider_id: CREATED_PROVIDER.id,
        models_url: "",
      }),
    });
  });

  it("submits models fetched from an empty protocol tab (fallback to chat) and manual models after selecting an Anthropic-only preset (v10 P2-3)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
      items: [{ id: "openai/gpt-5" }],
      truncated: false,
      checked_at: "2026-12-05T10:00:00Z",
    });
    const { create } = setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /OpenRouter/ }));
    await user.click(screen.getByRole("button", { name: "OpenAI Responses" }));
    await user.click(screen.getByRole("button", { name: "获取模型列表" }));

    const chip = await screen.findByRole("button", { name: /openai\/gpt-5/ });
    await user.click(chip);
    expect(screen.getByText("已选 1 个")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body?.base_api).toBe("chat");
    expect(create.mock.calls[0]?.[0]?.body?.models).toEqual([
      expect.objectContaining({
        backend_model: "openai/gpt-5",
        protocols: ["chat"],
      }),
    ]);

    const manualInput = screen.getByPlaceholderText("添加模型 ID...");
    await user.type(manualInput, "my-custom-claude{Enter}");
    await user.click(within(picker).getByRole("button", { name: /Anthropic/ }));
    expect(screen.getByText("已选 1 个")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
    expect(create.mock.calls[1]?.[0]?.body?.base_api).toBe("anthropic");
    expect(create.mock.calls[1]?.[0]?.body?.models).toEqual([
      expect.objectContaining({
        backend_model: "my-custom-claude",
        protocols: ["anthropic"],
      }),
    ]);
  });

  it("preserves selection of a discovered model that overlaps preset recommended models when clearing an unrelated endpoint (v10 P2-4)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listPresets").mockResolvedValue({
      items: [
        {
          id: "tencent-token",
          name: "Tencent Token Plan",
          category: "vendor",
          upstream_provider: "openai_compatible",
          base_api: "chat",
          chat_base_url: "https://api.lkeap.cloud.tencent.com/coding/v3",
          anthropic_base_url: "https://api.lkeap.cloud.tencent.com/coding/anthropic",
          fetch_models: true,
          recommended_models: ["tc-code-latest"],
        },
      ],
    });
    vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
      items: [{ id: "tc-code-latest" }],
      truncated: false,
      checked_at: "2026-12-05T10:00:00Z",
    });
    const create = vi.spyOn(api.modelGateway, "createProvider").mockResolvedValue(CREATED_PROVIDER);
    renderSheet();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /Tencent Token Plan/ }));
    await user.click(screen.getByRole("button", { name: "获取模型列表" }));

    const chip = await screen.findByRole("button", { name: /tc-code-latest/ });
    await user.click(chip);
    expect(chip).toHaveAttribute("aria-pressed", "true");

    await user.click(screen.getByRole("button", { name: "Anthropic 兼容" }));
    await user.clear(screen.getByLabelText("Base URL"));

    const chipAfter = screen.getByRole("button", { name: /tc-code-latest/ });
    expect(chipAfter).toHaveAttribute("aria-pressed", "true");

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body?.base_api).toBe("chat");
    expect(create.mock.calls[0]?.[0]?.body?.models).toEqual([
      expect.objectContaining({
        backend_model: "tc-code-latest",
        protocols: ["chat"],
      }),
    ]);
  });

  it("preserves routable Anthropic endpoint and model when duplicating a legacy Chat-primary provider (v11 P2-1)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listPresets").mockResolvedValue({ items: SAMPLE_PRESETS });
    mockEditDeps([
      makeCatalogEntry({
        id: "mce_legacy_claude",
        provider_id: "mgw_legacy",
        backend_model: "claude-sonnet-5",
        display_name: "Claude Sonnet 5",
        protocols: ["anthropic"],
      }),
    ]);
    const create = vi.spyOn(api.modelGateway, "createProvider").mockResolvedValue(CREATED_PROVIDER);

    let capturedTemplate: ProviderEditorDuplicate | null = null;
    const { unmount } = renderSheet({
      initial: {
        ...CREATED_PROVIDER,
        id: "mgw_legacy",
        name: "Legacy Proxy",
        upstream_provider: "openai_compatible",
        upstream_base_url: "https://legacy.example.com/v1",
        base_api: "chat",
        chat_base_url: "",
        responses_base_url: "",
        anthropic_base_url: "",
      },
      onRequestDuplicate: (tpl) => {
        capturedTemplate = tpl;
      },
    });

    await screen.findByRole("button", { name: /claude-sonnet-5/ });
    await user.click(screen.getByRole("button", { name: "复制" }));
    expect(capturedTemplate).not.toBeNull();
    expect(capturedTemplate!.chatBaseUrl).toBe("https://legacy.example.com/v1");
    expect(capturedTemplate!.anthropicBaseUrl).toBe("https://legacy.example.com");
    unmount();

    renderSheet({ duplicateFrom: capturedTemplate });

    expect(await screen.findByText("已选 1 个")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body?.anthropic_base_url).toBe("https://legacy.example.com");
    expect(create.mock.calls[0]?.[0]?.body?.models).toEqual([
      expect.objectContaining({
        backend_model: "claude-sonnet-5",
        protocols: ["anthropic"],
      }),
    ]);
  });

  it("sends explicit empty anthropic_base_url on detect after clearing a saved sibling URL (v11 P2-3)", async () => {
    const user = userEvent.setup();
    mockEditDeps();
    const detectSpy = vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
      results: [
        {
          protocol: "chat",
          base_url: "https://relay.example.com/v1",
          ok: true,
          status_code: 200,
          latency_ms: 10,
        },
      ],
      checked_at: "2026-12-05T10:00:00Z",
    });
    renderSheet({
      initial: {
        ...CREATED_PROVIDER,
        chat_base_url: "https://relay.example.com/v1",
        responses_base_url: "",
        anthropic_base_url: "https://retired-anthropic.example.com",
      },
    });

    await user.click(await screen.findByRole("button", { name: "Anthropic 兼容" }));
    await user.clear(screen.getByLabelText("Base URL"));
    await user.click(screen.getByRole("button", { name: "检测协议" }));

    await waitFor(() => expect(detectSpy).toHaveBeenCalledTimes(1));
    expect(detectSpy).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({
        provider_id: CREATED_PROVIDER.id,
        base_api: "chat",
        chat_base_url: "https://relay.example.com/v1",
        anthropic_base_url: "",
      }),
    });
  });

  it("clears draft API key when manually changing billing-plan path on the same host (v11 P2-4)", async () => {
    const user = userEvent.setup();
    setup();

    const baseUrlInput = screen.getByLabelText("Base URL");
    const keyInput = screen.getByLabelText("API Key 1");
    await fillText(user, baseUrlInput, "https://ark.cn-beijing.volces.com/api/coding/v3");
    await fillText(user, keyInput, "sk-coding-plan-secret");
    expect(keyInput).toHaveValue("sk-coding-plan-secret");

    await user.clear(baseUrlInput);
    await fillText(user, baseUrlInput, "https://ark.cn-beijing.volces.com/api/v3");
    expect(keyInput).toHaveValue("");
  });

  it("does not undo user model deselections when re-clicking the already-selected preset card (v11 P3-5)", async () => {
    const user = userEvent.setup();
    const { create } = setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /火山方舟/ }));
    const arkChip = await screen.findByRole("button", { name: /ark-code-latest/ });
    expect(arkChip).toHaveAttribute("aria-pressed", "true");

    await user.click(arkChip);
    expect(arkChip).toHaveAttribute("aria-pressed", "false");
    await user.click(within(picker).getByRole("button", { name: /火山方舟/ }));
    expect(screen.getByRole("button", { name: /ark-code-latest/ })).toHaveAttribute(
      "aria-pressed",
      "false",
    );

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body?.models).toEqual([
      expect.objectContaining({ backend_model: "doubao-seed-2.1-pro" }),
    ]);
  });

  it("drops inherited official upstream_provider when duplicating custom URLs or clearing the last custom URL (v12 P1)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listPresets").mockResolvedValue({ items: SAMPLE_PRESETS });
    const create = vi.spyOn(api.modelGateway, "createProvider").mockResolvedValue(CREATED_PROVIDER);

    const { unmount } = renderSheet({
      duplicateFrom: makeDuplicate({
        name: "Anthropic Proxy (copy)",
        upstreamProvider: "anthropic",
        baseApi: "anthropic",
        anthropicBaseUrl: "https://proxy.example.com",
      }),
    });

    const keyInput = screen.getByLabelText("API Key 1");
    await fillText(user, keyInput, "sk-proxy-secret-key");
    const urlInput = screen.getByLabelText("Base URL");
    await user.clear(urlInput);

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body?.upstream_provider).toBeUndefined();
    expect(create.mock.calls[0]?.[0]?.body?.anthropic_base_url).toBeUndefined();
    unmount();

    renderSheet({
      duplicateFrom: makeDuplicate({
        name: "Official Anthropic (copy)",
        upstreamProvider: "anthropic",
        baseApi: "anthropic",
      }),
    });
    const officialKey = screen.getByLabelText("API Key 1");
    await fillText(user, officialKey, "sk-ant-official-key");
    expect(officialKey).toHaveValue("sk-ant-official-key");
    await fillText(user, screen.getByLabelText("Base URL"), "https://relay.example.com");
    expect(officialKey).toHaveValue("");
  });

  it("omits provider_id and base_url on detect and fetch after clearing a legacy upstream_base_url-only provider (v12 P2-3)", async () => {
    const user = userEvent.setup();
    mockEditDeps();
    const detectSpy = vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
      results: [{ protocol: "chat", base_url: "", ok: false, error_class: "no_address" }],
      checked_at: "2026-12-05T10:00:00Z",
    });
    const fetchSpy = vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
      items: [],
      truncated: false,
      error_class: "no_address",
      checked_at: "2026-12-05T10:00:00Z",
    });
    renderSheet({
      initial: {
        ...CREATED_PROVIDER,
        id: "mgw_legacy_clear",
        upstream_base_url: "https://legacy.example.com/v1",
        base_api: "chat",
        chat_base_url: "",
        responses_base_url: "",
        anthropic_base_url: "",
        fetch_models: true,
      },
    });

    const urlInput = await screen.findByLabelText("Base URL");
    expect(urlInput).toHaveValue("https://legacy.example.com/v1");
    await user.clear(urlInput);

    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detectSpy).toHaveBeenCalledTimes(1));
    expect(detectSpy.mock.calls[0]?.[0]?.body?.provider_id).toBeUndefined();
    expect(detectSpy.mock.calls[0]?.[0]?.body?.base_url).toBeUndefined();

    await user.click(screen.getByRole("button", { name: "获取模型列表" }));
    await waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(1));
    expect(fetchSpy.mock.calls[0]?.[0]?.body?.provider_id).toBeUndefined();
    expect(fetchSpy.mock.calls[0]?.[0]?.body?.base_url).toBeUndefined();
  });

  it("preserves /api/v1/responses wire path when duplicating a legacy path-prefixed provider (v12 P2-4)", async () => {
    const user = userEvent.setup();
    mockEditDeps([
      makeCatalogEntry({
        id: "mce_legacy_resp",
        provider_id: "mgw_legacy_prefix",
        backend_model: "gpt-5-codex",
        display_name: "GPT-5 Codex",
        protocols: ["responses"],
      }),
      makeCatalogEntry({
        id: "mce_legacy_anth",
        provider_id: "mgw_legacy_prefix",
        backend_model: "claude-sonnet-5",
        display_name: "Claude Sonnet 5",
        protocols: ["anthropic"],
      }),
    ]);
    let capturedTemplate: ProviderEditorDuplicate | null = null;
    renderSheet({
      initial: {
        ...CREATED_PROVIDER,
        id: "mgw_legacy_prefix",
        name: "Prefix Legacy",
        upstream_provider: "anthropic",
        upstream_base_url: "https://legacy.example.com/api",
        base_api: "responses",
        chat_base_url: "",
        responses_base_url: "",
        anthropic_base_url: "",
      },
      onRequestDuplicate: (tpl) => {
        capturedTemplate = tpl;
      },
    });

    await screen.findByRole("button", { name: /gpt-5-codex/ });
    await user.click(screen.getByRole("button", { name: "复制" }));
    expect(capturedTemplate).not.toBeNull();
    expect(capturedTemplate!.responsesBaseUrl).toBe("https://legacy.example.com/api/v1");
    expect(capturedTemplate!.anthropicBaseUrl).toBe("https://legacy.example.com/api");
    expect(capturedTemplate!.chatBaseUrl).toBe("");
    expect(capturedTemplate!.upstreamProvider).toBeUndefined();
  });

  it("keeps non-default selected plan when re-clicking the already-selected preset card (v12 P3-5)", async () => {
    const user = userEvent.setup();
    setup();

    const picker = await screen.findByTestId("provider-preset-picker");
    await user.click(within(picker).getByRole("button", { name: /火山方舟/ }));
    await user.click(within(picker).getByRole("button", { name: "Pay as you go" }));
    expect(screen.getByLabelText("Base URL")).toHaveValue(
      "https://ark.cn-beijing.volces.com/api/v3",
    );

    await user.click(within(picker).getByRole("button", { name: /火山方舟/ }));
    expect(screen.getByLabelText("Base URL")).toHaveValue(
      "https://ark.cn-beijing.volces.com/api/v3",
    );
  });

  it("preserves draft API key when typing equivalent /v1 suffix character-by-character, and clears on blur if stopped at /v (v12 P3-6)", async () => {
    const user = userEvent.setup();
    const { create } = setup();

    const baseUrlInput = screen.getByLabelText("Base URL");
    const keyInput = screen.getByLabelText("API Key 1");
    await fillInput(user, baseUrlInput, "https://relay.example.com/api");
    await fillInput(user, keyInput, "sk-keep-during-version-edit");
    expect(keyInput).toHaveValue("sk-keep-during-version-edit");

    await fillInput(user, baseUrlInput, "/v1");
    expect(baseUrlInput).toHaveValue("https://relay.example.com/api/v1");
    expect(keyInput).toHaveValue("sk-keep-during-version-edit");

    await user.type(baseUrlInput, "{Backspace}");
    expect(baseUrlInput).toHaveValue("https://relay.example.com/api/v");
    await user.tab();
    expect(keyInput).toHaveValue("");
    expect(create).not.toHaveBeenCalled();
  });

  it("does not restore official upstream_provider when clearing a relay URL before clicking Duplicate (v13 P1)", async () => {
    const user = userEvent.setup();
    mockEditDeps();
    let capturedTemplate: ProviderEditorDuplicate | null = null;
    renderSheet({
      initial: {
        ...CREATED_PROVIDER,
        id: "mgw_anth_relay",
        name: "Anthropic Relay",
        upstream_provider: "anthropic",
        upstream_base_url: "",
        base_api: "anthropic",
        chat_base_url: "",
        responses_base_url: "",
        anthropic_base_url: "https://relay.example.com",
      },
      onRequestDuplicate: (tpl) => {
        capturedTemplate = tpl;
      },
    });

    const urlInput = await screen.findByLabelText("Base URL");
    expect(urlInput).toHaveValue("https://relay.example.com");
    await user.clear(urlInput);
    const dupBtn = screen.getByRole("button", { name: "复制" });
    await waitFor(() => expect(dupBtn).toBeEnabled());
    await user.click(dupBtn);

    expect(capturedTemplate).not.toBeNull();
    expect(capturedTemplate!.anthropicBaseUrl).toBe("");
    expect(capturedTemplate!.upstreamProvider).toBeUndefined();
  });

  it.each([
    ["Detect", "检测协议", "sk-abort-on-v"],
    ["Fetch", "获取模型列表", "sk-abort-on-v-fetch"],
    ["Save", "添加", "sk-abort-on-v-save"],
  ] as const)(
    "aborts direct %s click from incomplete /api/v URL after blur clears key (v13 P2-2)",
    async (action, buttonName, key) => {
      const user = userEvent.setup();
      const detectSpy = vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
        results: [],
        checked_at: "2026-12-05T10:00:00Z",
      });
      const fetchSpy = vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
        items: [],
        truncated: false,
        checked_at: "2026-12-05T10:00:00Z",
      });
      const { create } = setup();

      const baseUrlInput = screen.getByLabelText("Base URL");
      const keyInput = screen.getByLabelText("API Key 1");
      await fillText(user, baseUrlInput, "https://relay.example.com/api");
      await fillText(user, keyInput, key);
      await fillInput(user, baseUrlInput, "/v");
      await user.click(screen.getByRole("button", { name: buttonName }));
      expect(keyInput).toHaveValue("");
      if (action === "Detect") expect(detectSpy).not.toHaveBeenCalled();
      else if (action === "Fetch") expect(fetchSpy).not.toHaveBeenCalled();
      else expect(create).not.toHaveBeenCalled();
    },
  );

  it("sends explicit empty upstream_base_url on Save after clearing a legacy provider URL (v13 P2-3)", async () => {
    const user = userEvent.setup();
    mockEditDeps();
    const updateSpy = vi
      .spyOn(api.modelGateway, "updateProvider")
      .mockResolvedValue(CREATED_PROVIDER);
    renderSheet({
      initial: {
        ...CREATED_PROVIDER,
        id: "mgw_legacy_save",
        upstream_base_url: "https://legacy.example.com/v1",
        base_api: "chat",
        chat_base_url: "",
        responses_base_url: "",
        anthropic_base_url: "",
      },
    });

    const urlInput = await screen.findByLabelText("Base URL");
    await user.clear(urlInput);
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
    expect(updateSpy.mock.calls[0]?.[0]?.body?.upstream_base_url).toBe("");
  });

  it("sends official base URL on Detect and Fetch for an untouched official duplicate (v13 P2-4)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listPresets").mockResolvedValue({ items: SAMPLE_PRESETS });
    const detectSpy = vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
      results: [
        { protocol: "chat", base_url: "https://api.openai.com/v1", ok: true, latency_ms: 42 },
      ],
      checked_at: "2026-12-05T10:00:00Z",
    });
    const fetchSpy = vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
      items: [{ id: "gpt-5" }],
      truncated: false,
      checked_at: "2026-12-05T10:00:00Z",
    });
    renderSheet({
      duplicateFrom: makeDuplicate({ name: "OpenAI (copy)", upstreamProvider: "openai" }),
    });

    await fillText(user, screen.getByLabelText("API Key 1"), "sk-openai-dup-key");
    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detectSpy).toHaveBeenCalledTimes(1));
    expect(detectSpy.mock.calls[0]?.[0]?.body).toEqual(
      expect.objectContaining({
        base_url: "https://api.openai.com/v1",
        base_api: "chat",
        api_key: "sk-openai-dup-key",
      }),
    );

    await user.click(screen.getByRole("button", { name: "获取模型列表" }));
    await waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(1));
    expect(fetchSpy.mock.calls[0]?.[0]?.body).toEqual(
      expect.objectContaining({
        base_url: "https://api.openai.com/v1",
        base_api: "chat",
        api_key: "sk-openai-dup-key",
      }),
    );
  });

  it("disables Duplicate until catalog finishes loading so models and protocol URLs are never dropped (v13 P2-5)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    let resolveCatalog!: (val: { items: CatalogEntry[] }) => void;
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveCatalog = resolve;
        }),
    );
    let capturedTemplate: ProviderEditorDuplicate | null = null;
    renderSheet({
      initial: {
        ...CREATED_PROVIDER,
        id: "mgw_legacy_loading",
        name: "Loading Legacy",
        upstream_provider: "openai_compatible",
        upstream_base_url: "https://legacy.example.com/api",
        base_api: "chat",
        chat_base_url: "",
        responses_base_url: "",
        anthropic_base_url: "",
      },
      onRequestDuplicate: (tpl) => {
        capturedTemplate = tpl;
      },
    });

    const dupBtn = screen.getByRole("button", { name: "复制" });
    expect(dupBtn).toBeDisabled();

    resolveCatalog({
      items: [
        makeCatalogEntry({
          id: "mce_resp_late",
          provider_id: "mgw_legacy_loading",
          backend_model: "gpt-5-codex",
          display_name: "GPT-5 Codex",
          protocols: ["responses"],
        }),
      ],
    });

    await waitFor(() => expect(dupBtn).toBeEnabled());
    await user.click(dupBtn);
    expect(capturedTemplate).not.toBeNull();
    expect(capturedTemplate!.responsesBaseUrl).toBe("https://legacy.example.com/api/v1");
    expect(capturedTemplate!.models).toEqual([
      expect.objectContaining({ id: "gpt-5-codex", protocols: ["responses"] }),
    ]);
  });

  it("keeps Duplicate disabled after catalog load error and enables it after Retry succeeds (v14 P2-1)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    const listCatalog = vi
      .spyOn(api.modelGateway, "listModelCatalogEntries")
      .mockRejectedValueOnce(new Error("temporary catalog outage"))
      .mockResolvedValueOnce({
        items: [
          makeCatalogEntry({
            id: "mce_retry_resp",
            provider_id: "mgw_legacy_err",
            backend_model: "gpt-5-codex",
            display_name: "GPT-5 Codex",
            protocols: ["responses"],
          }),
        ],
      });
    let capturedTemplate: ProviderEditorDuplicate | null = null;
    renderSheet({
      initial: {
        ...CREATED_PROVIDER,
        id: "mgw_legacy_err",
        name: "Errored Legacy",
        upstream_provider: "openai_compatible",
        upstream_base_url: "https://legacy.example.com/api",
        base_api: "chat",
        chat_base_url: "",
        responses_base_url: "",
        anthropic_base_url: "",
      },
      onRequestDuplicate: (tpl) => {
        capturedTemplate = tpl;
      },
    });

    const retryBtn = await screen.findByRole("button", { name: "重试" });
    const dupBtn = screen.getByRole("button", { name: "复制" });
    expect(dupBtn).toBeDisabled();

    await user.click(retryBtn);
    await waitFor(() => expect(listCatalog).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(dupBtn).toBeEnabled());
    await user.click(dupBtn);
    expect(capturedTemplate).not.toBeNull();
    expect(capturedTemplate!.responsesBaseUrl).toBe("https://legacy.example.com/api/v1");
    expect(capturedTemplate!.models).toEqual([
      expect.objectContaining({ id: "gpt-5-codex", protocols: ["responses"] }),
    ]);
  });

  it("preserves official upstream_provider when editing only models_url on an official duplicate (v14 P2-2)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listPresets").mockResolvedValue({ items: SAMPLE_PRESETS });
    const create = vi.spyOn(api.modelGateway, "createProvider").mockResolvedValue(CREATED_PROVIDER);
    renderSheet({
      duplicateFrom: makeDuplicate({ name: "OpenAI (copy)", upstreamProvider: "openai" }),
    });

    await user.click(screen.getByRole("button", { name: /更多端点/ }));
    await fillText(user, screen.getByLabelText("模型列表地址"), "https://api.openai.com/v1/models");
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body).toEqual(
      expect.objectContaining({
        upstream_provider: "openai",
        models_url: "https://api.openai.com/v1/models",
      }),
    );
  });

  it("submits Save on first click after leaving /api/v to edit Name (v14 P3-4)", async () => {
    const user = userEvent.setup();
    const { create } = setup();

    const baseUrlInput = screen.getByLabelText("Base URL");
    const keyInput = screen.getByLabelText("API Key 1");
    const nameInput = screen.getByLabelText("名称");
    await fillText(user, baseUrlInput, "https://relay.example.com/api");
    await fillText(user, keyInput, "sk-leave-for-name");
    await fillInput(user, baseUrlInput, "/v");

    await user.click(nameInput);
    expect(keyInput).toHaveValue("");
    await fillText(user, nameInput, "Relay v");

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body?.name).toBe("Relay v");
    expect(create.mock.calls[0]?.[0]?.body?.accounts).toBeUndefined();
  });

  it("assigns publishable chat protocol to manually added models on an official Gemini duplicate even on the Responses tab (v15 P2-2)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listPresets").mockResolvedValue({ items: SAMPLE_PRESETS });
    const create = vi.spyOn(api.modelGateway, "createProvider").mockResolvedValue(CREATED_PROVIDER);
    renderSheet({
      duplicateFrom: makeDuplicate({ name: "Gemini (copy)", upstreamProvider: "gemini" }),
    });

    await user.click(screen.getByRole("button", { name: "OpenAI Responses" }));
    await fillInput(user, screen.getByPlaceholderText("添加模型 ID..."), "gemini-2.5-pro");
    await user.click(screen.getByRole("button", { name: "添加模型" }));
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body).toEqual(
      expect.objectContaining({
        upstream_provider: "gemini",
        base_api: "gemini",
        models: [
          expect.objectContaining({
            backend_model: "gemini-2.5-pro",
            protocols: ["gemini"],
          }),
        ],
      }),
    );
  });

  it("allows deliberate keyboard Tab + Enter on Detect immediately after blur clears key on /api/v (v15 P3-3)", async () => {
    const user = userEvent.setup();
    const detectSpy = vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
      results: [
        { protocol: "chat", base_url: "https://relay.example.com/api/v", ok: true, latency_ms: 10 },
      ],
      checked_at: "2026-12-05T10:00:00Z",
    });
    setup();

    const baseUrlInput = screen.getByLabelText("Base URL");
    const keyInput = screen.getByLabelText("API Key 1");
    await fillText(user, baseUrlInput, "https://relay.example.com/api");
    await fillText(user, keyInput, "sk-tab-enter-key");
    await fillInput(user, baseUrlInput, "/v");

    await user.tab();
    expect(keyInput).toHaveValue("");
    expect(screen.getByRole("button", { name: "检测协议" })).toHaveFocus();

    await user.keyboard("{Enter}");
    await waitFor(() => expect(detectSpy).toHaveBeenCalledTimes(1));
    expect(detectSpy.mock.calls[0]?.[0]?.body?.api_key).toBeUndefined();
  });

  it.each([
    {
      label: "tags fetched models as chat and creates catalog entries directly (v16 P2-1)",
      providerId: "mgw_gem_official",
      entryId: "mce_gem_1",
      runDetectFirst: false,
    },
    {
      label: "preserves selected fetched model after Detect -> Use detected (v17 P2-1)",
      providerId: "mgw_gem_detect",
      entryId: "mce_gem_2",
      runDetectFirst: true,
    },
  ])(
    "editing an official Gemini provider on the Responses tab: $label",
    async ({ providerId, entryId, runDetectFirst }) => {
      const user = userEvent.setup();
      mockEditDeps();
      const fetchSpy = vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
        items: [{ id: "gemini-2.5-pro" }],
        truncated: false,
        checked_at: "2026-12-06T00:00:00Z",
      });
      if (runDetectFirst) {
        vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
          results: [
            {
              protocol: "chat",
              base_url: "https://generativelanguage.googleapis.com/v1beta/openai",
              ok: true,
              latency_ms: 35,
              model: "gemini-2.5-pro",
            },
          ],
          checked_at: "2026-12-06T00:00:00Z",
        });
      }
      vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);
      const createCatalogSpy = vi
        .spyOn(api.modelGateway, "createModelCatalogEntry")
        .mockResolvedValue(
          makeCatalogEntry({
            id: entryId,
            provider_id: providerId,
            backend_model: "gemini-2.5-pro",
            protocols: ["chat"],
          }),
        );
      renderSheet({
        initial: {
          ...CREATED_PROVIDER,
          id: providerId,
          name: "Official Gemini",
          upstream_provider: "gemini",
          upstream_base_url: "",
          base_api: "chat",
          chat_base_url: "",
          responses_base_url: "",
          anthropic_base_url: "",
          fetch_models: true,
        },
      });

      await user.click(screen.getByRole("button", { name: "OpenAI Responses" }));
      await user.click(screen.getByRole("button", { name: "获取模型列表" }));
      await waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(1));
      expect(fetchSpy.mock.calls[0]?.[0]?.body?.base_api).toBe("chat");

      await user.click(await screen.findByRole("button", { name: /gemini-2\.5-pro/ }));
      if (runDetectFirst) {
        await user.click(screen.getByRole("button", { name: "检测协议" }));
        await user.click(await screen.findByRole("button", { name: "使用检测结果" }));
      }
      await user.click(screen.getByRole("button", { name: "保存" }));

      await waitFor(() => expect(createCatalogSpy).toHaveBeenCalledTimes(1));
      expect(createCatalogSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          headers: { "X-OpenGent-Tenant": "acme" },
          path: { provider: providerId },
          body: expect.objectContaining({
            backend_model: "gemini-2.5-pro",
            protocols: ["chat"],
          }),
          signal: expect.any(AbortSignal),
        }),
      );
    },
  );

  it("shows non-blocking error and Retry button when preset catalog fetch fails, recovering on Retry (v17 P3-3)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    const listPresets = vi
      .spyOn(api.modelGateway, "listPresets")
      .mockRejectedValueOnce(new Error("preset fetch failed"))
      .mockResolvedValueOnce({ items: SAMPLE_PRESETS });
    renderSheet();

    const picker = await screen.findByTestId("provider-preset-picker");
    expect(within(picker).getByRole("alert")).toBeInTheDocument();
    expect(screen.getByLabelText("名称")).toBeInTheDocument();

    await user.click(within(picker).getByRole("button", { name: "重试" }));
    await waitFor(() => expect(listPresets).toHaveBeenCalledTimes(2));
    expect(await within(picker).findByRole("button", { name: /Anthropic/ })).toBeInTheDocument();
  });
});
