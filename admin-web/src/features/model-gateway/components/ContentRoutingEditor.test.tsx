import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { RouteContentRouting, RouteMemberInput } from "~/features/model-gateway/api";
import { ContentRoutingEditor } from "~/features/model-gateway/components/ContentRoutingEditor";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

afterEach(() => vi.restoreAllMocks());

const NATIVE_PROVIDER = makeGatewayProvider({
  name: "Native OpenAI",
  upstream_provider: "openai",
  upstream_base_url: "https://api.openai.com/v1",
  created_at: "2026-12-05T08:00:00Z",
  updated_at: "2026-12-05T08:00:00Z",
});

const MEMBERS: RouteMemberInput[] = [
  {
    id: "mrm_1",
    provider_id: "mgw_native",
    backend_model: "gpt-5",
    protocol: "chat",
    weight: 1,
  },
];

function Harness({
  initial,
  onEmit,
}: {
  initial?: RouteContentRouting;
  onEmit: (v: RouteContentRouting | undefined) => void;
}) {
  const [val, setVal] = useState<RouteContentRouting | undefined>(initial);
  return (
    <ContentRoutingEditor
      tenant="acme"
      members={MEMBERS}
      providerNames={new Map([["mgw_native", "Native OpenAI"]])}
      value={val}
      onChange={(next) => {
        setVal(next);
        onEmit(next);
      }}
    />
  );
}

describe("ContentRoutingEditor", () => {
  it("clears decision_model when selecting the none option and preserves trailing commas while typing keywords", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [NATIVE_PROVIDER] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({
      items: [
        {
          id: "mce_1",
          provider_id: "mgw_native",
          backend_model: "gpt-5-mini",
          backend_route_ref: "",
          model_slug: "gpt-5-mini",
          display_name: "GPT-5 Mini",
          protocols: ["chat"],
          source: "manual",
          enabled: true,
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    const onEmit = vi.fn();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <Harness
          initial={{
            rules: [{ name: "r1", target_member_index: 0, target_member_ref: "mrm_1" }],
            decision_model: {
              provider_id: "mgw_native",
              backend_model: "gpt-5-mini",
              protocol: "chat",
              timeout_ms: 3000,
            },
          }}
          onEmit={onEmit}
        />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button", { name: "+ 添加条件" }));
    await user.click(await screen.findByRole("button", { name: "关键词" }));
    const kwInput = await screen.findByPlaceholderText(/逗号分隔/);
    await fillInput(user, kwInput, "翻译,");
    expect(kwInput).toHaveValue("翻译,");
    await fillInput(user, kwInput, "总结");
    expect(kwInput).toHaveValue("翻译,总结");
    expect(onEmit.mock.lastCall?.[0]?.rules?.[0]?.keywords).toEqual(["翻译", "总结"]);

    const decisionTrigger = screen.getByRole("combobox", { name: "决策模型（可选）" });
    await user.click(decisionTrigger);
    await user.click(await screen.findByRole("option", { name: "不使用决策模型" }));
    expect(onEmit.mock.lastCall?.[0]?.decision_model).toBeUndefined();
    expect(onEmit.mock.lastCall?.[0]?.rules).toHaveLength(1);
  });

  it("supports progressive condition adding, explicit segmented toggle + removal for has_images, rule reordering, and pre-seeded new rules", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [NATIVE_PROVIDER] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const onEmit = vi.fn();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <Harness
          initial={{
            rules: [{ name: "img-rule", target_member_index: 0, target_member_ref: "mrm_1" }],
          }}
          onEmit={onEmit}
        />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button", { name: "+ 添加条件" }));
    await user.click(await screen.findByRole("button", { name: "图片 / 文件" }));
    expect(onEmit.mock.lastCall?.[0]?.rules?.[0]?.has_images).toBe(true);
    await user.click(screen.getByRole("button", { name: "不含图片" }));
    expect(onEmit.mock.lastCall?.[0]?.rules?.[0]?.has_images).toBe(false);
    expect(screen.getByRole("button", { name: "不含图片" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await user.click(screen.getByRole("button", { name: "移除条件" }));
    expect(onEmit.mock.lastCall?.[0]?.rules?.[0]?.has_images).toBeUndefined();

    await user.click(screen.getByRole("button", { name: "添加规则" }));
    expect(onEmit.mock.lastCall?.[0]?.rules).toHaveLength(2);
    expect(onEmit.mock.lastCall?.[0]?.rules?.[1]?.has_tools).toBe(true);

    await user.click(screen.getByRole("button", { name: "上移第 2 条规则" }));
    expect(onEmit.mock.lastCall?.[0]?.rules?.[0]?.name).toBe("rule-2");
    expect(onEmit.mock.lastCall?.[0]?.rules?.[1]?.name).toBe("img-rule");
  });

  it("explains when no active native providers exist for decision models", async () => {
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] });
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <Harness onEmit={vi.fn()} />
      </QueryClientProvider>,
    );
    expect(await screen.findByTestId("decision-native-empty")).toBeVisible();
  });

  it("defers decision model catalog fetch until open or focus, preserves selected model label, and retries once on error recovery", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      security_policy: { model_gateway_content_routing: true },
    } as never);
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [NATIVE_PROVIDER] });
    const listCatalog = vi
      .spyOn(api.modelGateway, "listModelCatalogEntries")
      .mockRejectedValueOnce(new Error("temporary catalog outage"))
      .mockResolvedValueOnce({
        items: [
          {
            id: "mce_1",
            provider_id: "mgw_native",
            backend_model: "gpt-5-mini",
            backend_route_ref: "",
            model_slug: "gpt-5-mini",
            display_name: "GPT-5 Mini",
            protocols: ["chat"],
            source: "manual",
            enabled: true,
            created_at: "2026-12-05T08:00:00Z",
            updated_at: "2026-12-05T08:00:00Z",
          },
          {
            id: "mce_2",
            provider_id: "mgw_native",
            backend_model: "gpt-5-nano",
            backend_route_ref: "",
            model_slug: "gpt-5-nano",
            display_name: "GPT-5 Nano",
            protocols: ["responses"],
            source: "manual",
            enabled: true,
            created_at: "2026-12-05T08:00:00Z",
            updated_at: "2026-12-05T08:00:00Z",
          },
        ],
      });
    const onEmit = vi.fn();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });

    render(
      <QueryClientProvider client={client}>
        <Harness
          initial={{
            rules: [{ name: "r1", target_member_index: 0, target_member_ref: "mrm_1" }],
            decision_model: {
              provider_id: "mgw_native",
              backend_model: "gpt-5-mini",
              protocol: "chat",
              timeout_ms: 3000,
            },
          }}
          onEmit={onEmit}
        />
      </QueryClientProvider>,
    );

    const modelSelect = await screen.findByRole("combobox", { name: "选择模型" });
    expect(modelSelect).toHaveTextContent("gpt-5-mini");
    expect(listCatalog).toHaveBeenCalledTimes(0);

    fireEvent.focus(modelSelect);
    await waitFor(() => expect(listCatalog).toHaveBeenCalledTimes(1));
    expect(modelSelect).toHaveTextContent("gpt-5-mini");

    await user.click(modelSelect);
    await waitFor(() => expect(listCatalog).toHaveBeenCalledTimes(2));
    await user.click(await screen.findByRole("option", { name: "gpt-5-nano" }));
    expect(onEmit.mock.lastCall?.[0]?.decision_model).toMatchObject({
      provider_id: "mgw_native",
      backend_model: "gpt-5-nano",
      protocol: "responses",
    });
  });

  it("keeps the decision model picker open without remounting when lazy load resolves more than 60 options", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      security_policy: { model_gateway_content_routing: true },
    } as never);
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [NATIVE_PROVIDER] });

    let resolveCatalog!: (val: unknown) => void;
    const listCatalog = vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockImplementation(
      () =>
        new Promise<unknown>((resolve) => {
          resolveCatalog = resolve;
        }) as ReturnType<typeof api.modelGateway.listModelCatalogEntries>,
    );

    const onEmit = vi.fn();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });

    render(
      <QueryClientProvider client={client}>
        <Harness
          initial={{
            rules: [{ name: "r1", target_member_index: 0, target_member_ref: "mrm_1" }],
            decision_model: {
              provider_id: "mgw_native",
              backend_model: "",
              protocol: "chat",
              timeout_ms: 3000,
            },
          }}
          onEmit={onEmit}
        />
      </QueryClientProvider>,
    );

    const modelSelect = await screen.findByRole("combobox", { name: "选择模型" });
    expect(listCatalog).toHaveBeenCalledTimes(0);

    await user.click(modelSelect);
    await waitFor(() => expect(listCatalog).toHaveBeenCalledTimes(1));
    expect(modelSelect).toHaveAttribute("aria-expanded", "true");

    resolveCatalog({
      items: Array.from({ length: 70 }, (_, idx) => ({
        id: `mce_${idx}`,
        provider_id: "mgw_native",
        backend_model: `lazy-model-${String(idx).padStart(3, "0")}`,
        backend_route_ref: "",
        model_slug: `lazy-model-${String(idx).padStart(3, "0")}`,
        display_name: `Lazy Model ${idx}`,
        protocols: ["chat"],
        source: "manual",
        enabled: true,
        created_at: "2026-12-05T08:00:00Z",
        updated_at: "2026-12-05T08:00:00Z",
      })),
    });

    const option = await screen.findByRole("option", { name: "lazy-model-000" });
    expect(modelSelect).toHaveAttribute("aria-expanded", "true");
    await user.click(option);
    expect(onEmit.mock.lastCall?.[0]?.decision_model).toMatchObject({
      provider_id: "mgw_native",
      backend_model: "lazy-model-000",
      protocol: "chat",
    });
  });

  it("paginates 100 content routing rules at 20 initially, expands with Show more, and preserves all 100 rules on edit", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [NATIVE_PROVIDER] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const onEmit = vi.fn();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    const manyRules = Array.from({ length: 100 }, (_, idx) => ({
      name: `rule-${String(idx).padStart(3, "0")}`,
      target_member_index: 0,
      target_member_ref: "mrm_1",
      has_tools: true,
    }));

    render(
      <QueryClientProvider client={client}>
        <Harness initial={{ rules: manyRules }} onEmit={onEmit} />
      </QueryClientProvider>,
    );

    expect(screen.getByDisplayValue("rule-000")).toBeInTheDocument();
    expect(screen.getByDisplayValue("rule-019")).toBeInTheDocument();
    expect(screen.queryByDisplayValue("rule-020")).toBeNull();
    const moreBar = screen.getByTestId("content-routing-rules-more");
    expect(moreBar).toHaveTextContent("20");
    expect(moreBar).toHaveTextContent("100");

    await user.click(screen.getByRole("button", { name: "显示更多" }));
    expect(screen.getByDisplayValue("rule-039")).toBeInTheDocument();
    expect(screen.queryByDisplayValue("rule-040")).toBeNull();

    fireEvent.change(screen.getByDisplayValue("rule-000"), {
      target: { value: "rule-000-edited" },
    });
    expect(onEmit.mock.lastCall?.[0]?.rules).toHaveLength(100);
    expect(onEmit.mock.lastCall?.[0]?.rules?.[0]?.name).toBe("rule-000-edited");
  });
});
