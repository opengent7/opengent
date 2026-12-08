import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type {
  GatewayProvider,
  RouteContentRouting,
  RouteMemberInput,
} from "~/features/model-gateway/api";
import { ContentRoutingEditor } from "~/features/model-gateway/components/ContentRoutingEditor";

afterEach(() => vi.restoreAllMocks());

const NATIVE_PROVIDER: GatewayProvider = {
  id: "mgw_native",
  plugin_key: "opengent",
  conversion: "opengent",
  provider_kind: "native",
  plugin_version: "",
  name: "Native OpenAI",
  upstream_provider: "openai",
  upstream_base_url: "https://api.openai.com/v1",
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
  created_at: "2026-12-05T08:00:00Z",
  updated_at: "2026-12-05T08:00:00Z",
};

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
    await user.type(kwInput, "翻译,");
    expect(kwInput).toHaveValue("翻译,");
    await user.type(kwInput, "总结");
    expect(kwInput).toHaveValue("翻译,总结");
    expect(onEmit.mock.lastCall?.[0]?.rules?.[0]?.keywords).toEqual(["翻译", "总结"]);

    const decisionTrigger = screen.getByRole("combobox", { name: "决策模型（可选）" });
    await user.click(decisionTrigger);
    await user.click(await screen.findByRole("option", { name: "不使用决策模型" }));
    expect(onEmit.mock.lastCall?.[0]?.decision_model).toBeUndefined();
    expect(onEmit.mock.lastCall?.[0]?.rules).toHaveLength(1);
  });

  it("supports progressive condition adding, 2-state flip + removal for has_images", async () => {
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
    await user.click(screen.getByRole("button", { name: "含图片" }));
    expect(onEmit.mock.lastCall?.[0]?.rules?.[0]?.has_images).toBe(false);
    expect(screen.getByRole("button", { name: "不含图片" })).toBeVisible();
    await user.click(screen.getByRole("button", { name: "移除条件" }));
    expect(onEmit.mock.lastCall?.[0]?.rules?.[0]?.has_images).toBeUndefined();
  });
});
