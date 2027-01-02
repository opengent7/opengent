import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type {
  ExternalPricing,
  ExternalQuota,
  ExternalUsage,
  GatewayProvider,
  ProviderCapabilities,
} from "~/features/model-gateway/api";
import { ExternalUsageCard } from "~/features/model-gateway/components/ExternalUsageCard";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { fillInput, renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const PROVIDER = makeGatewayProvider({
  id: "mgw_s2a",
  plugin_key: "sub2api",
  provider_kind: "external_connector",
  plugin_version: "1.1.0",
  name: "Sub2API",
  upstream_provider: "",
  backend_version: "0.2.16",
  inference_base_url: "https://s2a.example.com",
  inference_key_last4: "abcd",
});

const NOW = "2026-10-25T08:00:00Z";
const META = { source: "backend_reported" as const, observed_at: NOW, backend_version: "0.2.16" };

function caps(supported: string[]): ProviderCapabilities {
  const all = [
    "quota.read",
    "usage.read",
    "usage.reconcile",
    "pricing.read",
    "accounts.read",
    "routes.read",
    "routes.write",
    "tokens.issue",
    "oauth",
  ];
  return {
    provider_id: PROVIDER.id,
    plugin_key: "sub2api",
    plugin_version: "1.1.0",
    available_tiers: ["inference"],
    items: [
      { capability: "inference", tier: "inference", status: "supported" },
      ...all.map((c) =>
        supported.includes(c)
          ? { capability: c, tier: "inference" as const, status: "supported" as const }
          : {
              capability: c,
              tier: "dedicated" as const,
              status: "unsupported" as const,
              reason: "not_verified" as const,
            },
      ),
    ],
  };
}

const QUOTA: ExternalQuota = {
  ok: true,
  checked_at: NOW,
  quota: {
    ...META,
    scope: "key",
    unit: "usd",
    unlimited: false,
    limit: "50",
    used: "12.5",
    remaining: "37.5",
    key_status: "active",
    windows: [{ window: "5h", limit: "5", used: "1.25" }],
  },
};
const USAGE: ExternalUsage = {
  ok: true,
  checked_at: NOW,
  usage: {
    ...META,
    warnings: ["version_mismatch"],
    unit: "usd",
    from: "2026-09-26",
    to: "2026-10-25",
    totals: [
      {
        period: "today",
        requests: 3,
        input_tokens: 300,
        output_tokens: 30,
        cache_read_tokens: 0,
        cache_write_tokens: 0,
        total_tokens: 330,
        costs: [
          { cost_basis: "standard", amount: "0.75" },
          { cost_basis: "actual", amount: "0.375" },
        ],
      },
    ],
    daily: [],
    models: [],
  },
};
const PRICING: ExternalPricing = {
  ok: false,
  error_class: "management_forbidden",
  checked_at: NOW,
};

function renderCard(provider: GatewayProvider = PROVIDER) {
  return renderWithQueryClient(<ExternalUsageCard tenant="acme" provider={provider} />);
}

function setup(supported: string[]) {
  const spies = {
    caps: vi
      .spyOn(api.modelGateway, "getProviderCapabilities")
      .mockResolvedValue(caps(supported) as never),
    quota: vi.spyOn(api.modelGateway, "getProviderExternalQuota").mockResolvedValue(QUOTA as never),
    usage: vi.spyOn(api.modelGateway, "getProviderExternalUsage").mockResolvedValue(USAGE as never),
    pricing: vi
      .spyOn(api.modelGateway, "getProviderExternalPricing")
      .mockResolvedValue(PRICING as never),
  };
  renderCard();
  return spies;
}

it("reads the supported backend figures and labels them as backend reported", async () => {
  const spies = setup(["quota.read", "usage.read", "pricing.read"]);
  expect(screen.getByText("额度与用量（后端上报，不用于结算）")).toBeInTheDocument();
  const quota = await screen.findByTestId("external-quota");
  expect(within(quota).getByText("37.5 美元")).toBeInTheDocument();
  expect(within(quota).getByText("推理 Key")).toBeInTheDocument();
  const usage = await screen.findByTestId("external-usage");
  expect(within(usage).getByText(/标准费用 0\.75 美元, 实际扣除 0\.375 美元/)).toBeInTheDocument();
  expect(within(usage).getByText(/后端版本与验证版本不同/)).toBeInTheDocument();
  expect(await screen.findByText("后端拒绝了凭据，更新凭据前不再读取")).toBeInTheDocument();
  expect(spies.quota).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { provider: "mgw_s2a" },
    signal: expect.any(AbortSignal),
  });
  const badges = screen.getByRole("list", { name: "管理能力" });
  expect(within(badges).getAllByRole("listitem")).toHaveLength(9);
  expect(within(badges).getByText("外部账户")).toHaveAttribute(
    "title",
    "不可用：尚未实现或未验证（需要：专属后端）",
  );
});

it("does not call the backend for capabilities the connection lacks", async () => {
  const spies = setup([]);
  expect(await screen.findByTestId("external-usage-empty")).toBeInTheDocument();
  expect(spies.quota).not.toHaveBeenCalled();
  expect(spies.usage).not.toHaveBeenCalled();
  expect(spies.pricing).not.toHaveBeenCalled();
  expect(screen.queryByRole("button", { name: "重新读取" })).not.toBeInTheDocument();
});

const NAPI_META = {
  source: "backend_reported" as const,
  observed_at: NOW,
  backend_version: "v1.0.0-rc.44",
};

it("shows the New API single-user reads: wallet, requests with a filter, pricing and groups", async () => {
  const user = userEvent.setup();
  const supported = ["quota.read", "usage.read", "usage.reconcile", "pricing.read", "routes.read"];
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(supported) as never);
  vi.spyOn(api.modelGateway, "getProviderExternalQuota").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    quota: { ...NAPI_META, scope: "token", unit: "quota_points", unlimited: true, used: "200" },
    user_quota: {
      ...NAPI_META,
      scope: "balance",
      unit: "quota_points",
      unlimited: false,
      remaining: "900",
      used: "100",
    },
  } as never);
  const usage = vi.spyOn(api.modelGateway, "getProviderExternalUsage").mockImplementation(
    async ({ query }) =>
      ({
        ok: true,
        checked_at: NOW,
        usage: {
          ...NAPI_META,
          unit: "quota_points",
          from: "2026-09-26",
          to: "2026-10-25",
          total_tokens_only: true,
          totals: [
            {
              period: "range",
              requests: 4,
              input_tokens: 0,
              output_tokens: 0,
              cache_read_tokens: 0,
              cache_write_tokens: 0,
              total_tokens: 4000,
              costs: [{ cost_basis: "actual", amount: "400" }],
            },
          ],
          daily: [],
          models: [],
          requests: [
            {
              request_id: "20261025REQ1",
              created_at: NOW,
              model: "gpt-5",
              group: "default",
              prompt_tokens: 700,
              completion_tokens: 300,
              quota: "100",
              use_time_seconds: 2,
              is_stream: true,
            },
          ].filter((r) => !query?.request_id || r.request_id === query.request_id),
          requests_truncated: !query?.request_id,
        },
      }) as never,
  );
  vi.spyOn(api.modelGateway, "getProviderExternalPricing").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    pricing: {
      ...NAPI_META,
      billing_scope: "user",
      multipliers: [{ kind: "group", group: "vip", value: "1.5" }],
      models: [
        {
          model: "gpt-5",
          billing_mode: "ratio",
          model_ratio: "0.625",
          completion_ratio: "8",
          groups: ["default", "vip"],
        },
        { model: "midjourney", billing_mode: "per_request", model_price: "0.1" },
      ],
    },
  } as never);
  vi.spyOn(api.modelGateway, "getProviderExternalRoutes").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    routes: {
      ...NAPI_META,
      groups: [
        { name: "auto", auto: true },
        { name: "vip", ratio: "1.5" },
      ],
      models: ["gpt-5", "claude-sonnet-5"],
    },
  } as never);
  renderCard({ ...PROVIDER, id: "mgw_napi", plugin_key: "new-api" });
  const wallet = await screen.findByTestId("external-wallet");
  expect(within(wallet).getByText("900 额度点数")).toBeInTheDocument();
  const requests = await screen.findByTestId("external-requests");
  expect(within(requests).getByText("20261025REQ1")).toBeInTheDocument();
  expect(within(requests).getByText("700 / 300")).toBeInTheDocument();
  expect(within(requests).getByText("2 秒，流式")).toBeInTheDocument();
  expect(within(requests).getByText(/还有更早的请求/)).toBeInTheDocument();
  expect(screen.getByText(/后端的聚合只上报 Token 总数/)).toBeInTheDocument();
  expect(screen.getByText(/所选范围/)).toBeInTheDocument();

  await fillInput(user, within(requests).getByLabelText("按请求 ID 筛选"), "20261025NONE");
  await user.click(within(requests).getByRole("button", { name: "筛选" }));
  await waitFor(() =>
    expect(usage).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: "mgw_napi" },
      query: { request_id: "20261025NONE" },
      signal: expect.any(AbortSignal),
    }),
  );
  expect(await screen.findByText("范围内没有匹配的请求")).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "清除" }));
  expect(await screen.findByText("20261025REQ1")).toBeInTheDocument();

  const pricing = await screen.findByTestId("external-pricing");
  expect(within(pricing).getByText("分组倍率（vip）")).toBeInTheDocument();
  expect(within(pricing).getByText("模型倍率 0.625、补全倍率 8")).toBeInTheDocument();
  expect(within(pricing).getByText("每次 0.1")).toBeInTheDocument();
  const routes = await screen.findByTestId("external-routes");
  expect(within(routes).getByText("自动选择分组")).toBeInTheDocument();
  expect(within(routes).getByText("× 1.5")).toBeInTheDocument();
  expect(within(routes).getByText("claude-sonnet-5")).toBeInTheDocument();
});

it("virtualizes huge accounts, requests, and pricing tables and progressively caps route model badges", async () => {
  const user = userEvent.setup();
  const supported = ["quota.read", "usage.read", "usage.reconcile", "pricing.read", "routes.read"];
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(supported) as never);
  vi.spyOn(api.modelGateway, "getProviderExternalQuota").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    quota: {
      ...NAPI_META,
      scope: "accounts",
      unit: "signals",
      unlimited: false,
      accounts: Array.from({ length: 1000 }, (_, i) => ({
        account_id: `acc_${i}`,
        label: `account-${String(i).padStart(4, "0")}`,
        provider: "openai",
        signals: [{ name: "rem", value: "50" }],
      })),
    },
  } as never);
  vi.spyOn(api.modelGateway, "getProviderExternalUsage").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    usage: {
      ...NAPI_META,
      unit: "quota_points",
      from: "2026-09-26",
      to: "2026-10-25",
      totals: [],
      daily: [],
      models: [],
      requests: Array.from({ length: 3000 }, (_, i) => ({
        request_id: `REQ_${String(i).padStart(4, "0")}`,
        created_at: NOW,
        model: "gpt-5",
        group: "default",
        prompt_tokens: 500,
        completion_tokens: 200,
        quota: "10",
        use_time_seconds: 2,
        is_stream: true,
      })),
    },
  } as never);
  vi.spyOn(api.modelGateway, "getProviderExternalPricing").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    pricing: {
      ...NAPI_META,
      billing_scope: "user",
      multipliers: [],
      models: Array.from({ length: 3000 }, (_, i) => ({
        model: `pricing-model-${String(i).padStart(4, "0")}`,
        billing_mode: "ratio",
        model_ratio: "1.0",
        completion_ratio: "3.0",
        groups: ["default"],
      })),
    },
  } as never);
  vi.spyOn(api.modelGateway, "getProviderExternalRoutes").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    routes: {
      ...NAPI_META,
      groups: [{ name: "default", ratio: "1" }],
      models: Array.from({ length: 3000 }, (_, i) => `route-model-${String(i).padStart(4, "0")}`),
    },
  } as never);

  renderCard({ ...PROVIDER, id: "mgw_huge", plugin_key: "new-api" });

  const accountsWrap = await screen.findByTestId("external-account-quotas");
  const accountsTable = within(accountsWrap).getByRole("table");
  expect(accountsTable).toHaveAttribute("aria-rowcount", "1001");
  expect(within(accountsTable).getAllByRole("row").length).toBeLessThan(30);
  expect(within(accountsTable).getByText("account-0000")).toBeInTheDocument();
  expect(within(accountsTable).queryByText("account-0999")).toBeNull();
  const accountsScroller = accountsTable.closest('[data-slot="table-container"]') as HTMLElement;
  accountsScroller.scrollTop = 500 * 52;
  fireEvent.scroll(accountsScroller);
  await waitFor(() => expect(within(accountsTable).getByText("account-0500")).toBeInTheDocument());

  const requestsWrap = await screen.findByTestId("external-requests");
  const requestsTable = within(requestsWrap).getByRole("table");
  expect(requestsTable).toHaveAttribute("aria-rowcount", "3001");
  expect(within(requestsTable).getAllByRole("row").length).toBeLessThan(30);
  expect(within(requestsTable).getByText("REQ_0000")).toBeInTheDocument();
  expect(within(requestsTable).queryByText("REQ_2999")).toBeNull();
  const reqScroller = requestsTable.closest('[data-slot="table-container"]') as HTMLElement;
  reqScroller.scrollTop = 1500 * 56;
  fireEvent.scroll(reqScroller);
  await waitFor(() => expect(within(requestsTable).getByText("REQ_1500")).toBeInTheDocument());

  const pricingWrap = await screen.findByTestId("external-pricing");
  const pricingTable = within(pricingWrap).getByRole("table");
  expect(pricingTable).toHaveAttribute("aria-rowcount", "3001");
  expect(within(pricingTable).getAllByRole("row").length).toBeLessThan(30);
  expect(within(pricingTable).getByText("pricing-model-0000")).toBeInTheDocument();
  expect(within(pricingTable).queryByText("pricing-model-2999")).toBeNull();
  const pricingScroller = pricingTable.closest('[data-slot="table-container"]') as HTMLElement;
  pricingScroller.scrollTop = 1200 * 48;
  fireEvent.scroll(pricingScroller);
  await waitFor(() =>
    expect(within(pricingTable).getByText("pricing-model-1200")).toBeInTheDocument(),
  );

  const routesWrap = await screen.findByTestId("external-routes");
  const routesList = within(routesWrap).getByRole("list", { name: "可用模型" });
  expect(within(routesList).getAllByRole("listitem")).toHaveLength(60);
  expect(within(routesWrap).getByText("当前显示 60 / 3000 项")).toBeVisible();
  await user.click(within(routesWrap).getByRole("button", { name: "显示更多" }));
  expect(within(routesList).getAllByRole("listitem")).toHaveLength(120);
  expect(within(routesWrap).getByText("当前显示 120 / 3000 项")).toBeVisible();
});

it("handles sticky thead bottom scroll and variable-height multi-line rows via ResizeObserver without getBoundingClientRect", async () => {
  const total = 100;
  const origRO = globalThis.ResizeObserver;
  let roCallback: ResizeObserverCallback | null = null;
  class ControllableRO {
    constructor(cb: ResizeObserverCallback) {
      roCallback = cb;
    }
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  vi.stubGlobal("ResizeObserver", ControllableRO);
  try {
    const supported = ["usage.read", "usage.reconcile"];
    vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(
      caps(supported) as never,
    );
    vi.spyOn(api.modelGateway, "getProviderExternalUsage").mockResolvedValue({
      ok: true,
      checked_at: NOW,
      usage: {
        ...NAPI_META,
        unit: "quota_points",
        from: "2026-09-26",
        to: "2026-10-25",
        totals: [],
        daily: [],
        models: [],
        requests: Array.from({ length: total }, (_, i) => ({
          request_id: `REQ_${String(i).padStart(4, "0")}`,
          created_at: NOW,
          model: "gpt-5",
          group: "default",
          prompt_tokens: 500,
          completion_tokens: 200,
          cache_read_tokens: 100,
          cache_write_tokens: 50,
          account_id: `acc_${i}`,
          quota: "10",
          use_time_seconds: 2,
          is_stream: true,
        })),
      },
    } as never);

    renderCard({ ...PROVIDER, id: "mgw_var", plugin_key: "new-api" });

    const requestsWrap = await screen.findByTestId("external-requests");
    const table = within(requestsWrap).getByRole("table");
    const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
    const thead = table.querySelector("thead") as HTMLElement;
    const headerHeight = 40;
    const viewportHeight = 320;
    const getBcrSpy = vi.spyOn(Element.prototype, "getBoundingClientRect");

    const initialRows = Array.from(table.querySelectorAll<HTMLElement>("[data-virtual-index]"));
    const initialCount = initialRows.length;

    act(() => {
      roCallback?.(
        [
          {
            target: scroller,
            contentBoxSize: [{ blockSize: viewportHeight, inlineSize: 800 }],
            borderBoxSize: [{ blockSize: viewportHeight, inlineSize: 800 }],
            contentRect: { height: viewportHeight },
          } as unknown as ResizeObserverEntry,
          {
            target: thead,
            borderBoxSize: [{ blockSize: headerHeight, inlineSize: 800 }],
            contentRect: { height: headerHeight },
          } as unknown as ResizeObserverEntry,
          ...initialRows.map(
            (row) =>
              ({
                target: row,
                borderBoxSize: [{ blockSize: 110, inlineSize: 800 }],
                contentRect: { height: 110 },
              }) as unknown as ResizeObserverEntry,
          ),
        ],
        {} as ResizeObserver,
      );
    });

    await waitFor(() =>
      expect(table.querySelectorAll("[data-virtual-index]").length).toBeLessThan(initialCount),
    );

    const totalBodyHeight = initialCount * 110 + (total - initialCount) * 56;
    const physicalBottom = headerHeight + totalBodyHeight - viewportHeight;
    scroller.scrollTop = physicalBottom;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(within(table).getByText("REQ_0099")).toBeInTheDocument());
    expect(scroller.scrollTop).toBe(physicalBottom);
    expect(table.querySelector('tbody > tr[data-slot="table-spacer"]:last-child')).toBeNull();
    expect(getBcrSpy).not.toHaveBeenCalled();
  } finally {
    vi.stubGlobal("ResizeObserver", origRO);
  }
});

it("virtualizes huge external usage model breakdowns (2,000 models)", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(
    caps(["usage.read"]) as never,
  );
  vi.spyOn(api.modelGateway, "getProviderExternalUsage").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    usage: {
      ...NAPI_META,
      unit: "usd",
      from: "2026-09-26",
      to: "2026-10-25",
      totals: [],
      daily: [],
      models: Array.from({ length: 2000 }, (_, i) => ({
        model: `usage-model-${String(i).padStart(4, "0")}`,
        requests: i + 1,
        input_tokens: 100,
        output_tokens: 50,
        cache_read_tokens: 0,
        cache_write_tokens: 0,
        total_tokens: 150,
        costs: [],
      })),
    },
  } as never);

  renderCard({ ...PROVIDER, id: "mgw_models_2k", plugin_key: "new-api" });

  const usageWrap = await screen.findByTestId("external-usage");
  const list = within(usageWrap).getByTestId("external-usage-models-list");
  expect(list.querySelectorAll("[data-virtual-index]").length).toBeLessThan(35);
  expect(within(list).getByText("usage-model-0000")).toBeInTheDocument();
  expect(within(list).queryByText("usage-model-1999")).toBeNull();
  const initialBottomSpacer = list.querySelector('li[data-slot="list-spacer"]:last-child');
  expect(initialBottomSpacer).not.toBeNull();
  expect(initialBottomSpacer?.className).toContain("shrink-0");

  list.scrollTop = 1500 * 28;
  fireEvent.scroll(list);
  await waitFor(() => expect(within(list).getByText("usage-model-1500")).toBeInTheDocument());
  expect(within(list).queryByText("usage-model-0000")).toBeNull();
  const midSpacers = list.querySelectorAll('li[data-slot="list-spacer"]');
  expect(midSpacers.length).toBe(2);
  for (const spacer of midSpacers) {
    expect(spacer.className).toContain("shrink-0");
  }

  list.scrollTop = 2000 * 28;
  fireEvent.scroll(list);
  await waitFor(() => expect(within(list).getByText("usage-model-1999")).toBeInTheDocument());
  expect(list.querySelector('li[data-slot="list-spacer"]:last-child')).toBeNull();
});
