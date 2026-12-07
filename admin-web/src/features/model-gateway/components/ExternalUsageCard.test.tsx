import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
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

afterEach(() => vi.restoreAllMocks());

const PROVIDER: GatewayProvider = {
  id: "mgw_s2a",
  plugin_key: "sub2api",
  conversion: "opengent",
  provider_kind: "external_connector",
  plugin_version: "1.1.0",
  name: "Sub2API",
  upstream_provider: "",
  upstream_base_url: "",
  backend_version: "0.2.16",
  inference_base_url: "https://s2a.example.com",
  inference_key_last4: "abcd",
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
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalUsageCard tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
  return spies;
}

it("reads the supported backend figures and labels them as backend reported", async () => {
  const spies = setup(["quota.read", "usage.read", "pricing.read"]);
  expect(screen.getByText("额度与用量（后端上报，不用于结算）")).toBeInTheDocument();
  const quota = await screen.findByTestId("external-quota");
  expect(within(quota).getByText("37.5 美元")).toBeInTheDocument();
  expect(within(quota).getByText("推理 Key")).toBeInTheDocument();
  const usage = await screen.findByTestId("external-usage");
  expect(within(usage).getByText(/标准费用 0\.75 美元 · 实际扣除 0\.375 美元/)).toBeInTheDocument();
  expect(within(usage).getByText(/后端版本与锁定版本不同/)).toBeInTheDocument();
  // a failed read shows its class, not an error page
  expect(await screen.findByText("后端拒绝了凭据；更新凭据前不再读取")).toBeInTheDocument();
  expect(spies.quota).toHaveBeenCalledWith({ path: { provider: "mgw_s2a" } });
  const badges = screen.getByRole("list", { name: "管理能力" });
  expect(within(badges).getAllByRole("listitem")).toHaveLength(9);
  expect(within(badges).getByText("外部账户")).toHaveAttribute(
    "title",
    "不可用：尚未实现或未验收（需要：专属后端）",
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

it("shows the capabilities error", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockRejectedValue(new Error("boom"));
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalUsageCard tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
  expect(await screen.findByRole("alert")).toBeInTheDocument();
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
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalUsageCard
        tenant="acme"
        provider={{ ...PROVIDER, id: "mgw_napi", plugin_key: "new-api" }}
      />
    </QueryClientProvider>,
  );
  const wallet = await screen.findByTestId("external-wallet");
  expect(within(wallet).getByText("900 额度点数")).toBeInTheDocument();
  const requests = await screen.findByTestId("external-requests");
  expect(within(requests).getByText("20261025REQ1")).toBeInTheDocument();
  expect(within(requests).getByText("700 / 300")).toBeInTheDocument();
  expect(within(requests).getByText("2 秒 · 流式")).toBeInTheDocument();
  expect(within(requests).getByText(/范围内还有更早的请求/)).toBeInTheDocument();
  expect(screen.getByText(/后端的聚合只上报 Token 总数/)).toBeInTheDocument();
  expect(screen.getByText(/所选范围/)).toBeInTheDocument();

  await user.type(within(requests).getByLabelText("按请求 ID 筛选"), "20261025NONE");
  await user.click(within(requests).getByRole("button", { name: "筛选" }));
  await waitFor(() =>
    expect(usage).toHaveBeenLastCalledWith({
      path: { provider: "mgw_napi" },
      query: { request_id: "20261025NONE" },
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

it("explains a wallet read that failed while the token quota succeeded", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(
    caps(["quota.read"]) as never,
  );
  vi.spyOn(api.modelGateway, "getProviderExternalQuota").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    quota: { ...NAPI_META, scope: "token", unit: "quota_points", unlimited: true, used: "200" },
    user_quota_error_class: "management_forbidden",
  } as never);
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalUsageCard
        tenant="acme"
        provider={{ ...PROVIDER, id: "mgw_napi", plugin_key: "new-api" }}
      />
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/钱包读取失败：后端拒绝了凭据/)).toBeInTheDocument();
});

it("shows CLIProxyAPI account watermarks and request counts at the dedicated level", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(
    caps(["quota.read", "usage.read"]) as never,
  );
  vi.spyOn(api.modelGateway, "getProviderExternalQuota").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    quota: {
      ...META,
      backend_version: "v8.0.36",
      scope: "accounts",
      unit: "signals",
      unlimited: false,
      accounts: [
        {
          account_id: "3f2a9c0d1e4b5a67",
          label: "d***@e***.com",
          provider: "codex",
          signals: [{ name: "x-codex-primary-used-percent", value: "45" }],
          models: [{ model: "gpt-5", signals: [{ name: "retry-after", value: "30" }] }],
        },
      ],
    },
  } as never);
  vi.spyOn(api.modelGateway, "getProviderExternalUsage").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    usage: {
      ...META,
      unit: "requests",
      request_counts_only: true,
      from: "2026-09-26",
      to: "2026-10-25",
      totals: [
        {
          period: "since_restart",
          requests: 10,
          failed_requests: 2,
          input_tokens: 0,
          output_tokens: 0,
          cache_read_tokens: 0,
          cache_write_tokens: 0,
          total_tokens: 0,
        },
      ],
      daily: [],
      models: [],
    },
  } as never);
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalUsageCard tenant="acme" provider={{ ...PROVIDER, plugin_key: "cliproxyapi" }} />
    </QueryClientProvider>,
  );
  const quotas = await screen.findByTestId("external-account-quotas");
  expect(within(quotas).getByText("d***@e***.com")).toBeInTheDocument();
  expect(within(quotas).getByText(/x-codex-primary-used-percent=45/)).toBeInTheDocument();
  expect(within(quotas).getByText(/gpt-5: retry-after=30/)).toBeInTheDocument();
  const usage = await screen.findByTestId("external-usage");
  expect(within(usage).getByText("后端启动以来")).toBeInTheDocument();
  expect(within(usage).getByText("10 次请求 · 其中失败 2 次")).toBeInTheDocument();
  expect(within(usage).getByText(/只上报请求次数/)).toBeInTheDocument();
});

it("shows Sub2API admin request details and a failed detail read separately", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(
    caps(["usage.read", "usage.reconcile"]) as never,
  );
  const usage = vi.spyOn(api.modelGateway, "getProviderExternalUsage").mockResolvedValue({
    ...USAGE,
    usage: {
      ...USAGE.usage!,
      warnings: [],
      requests: [
        {
          request_id: "33333333-0000-4000-8000-000000000001",
          created_at: NOW,
          model: "claude-sonnet-5",
          group: "7",
          prompt_tokens: 10,
          completion_tokens: 2,
          cache_read_tokens: 50,
          cache_write_tokens: 5,
          use_time_seconds: 2,
          duration_ms: 2500,
          is_stream: false,
          account_id: "b049cab6ae86bf1b",
          costs: [
            { cost_basis: "standard", amount: "0.2" },
            { cost_basis: "actual", amount: "0.3" },
          ],
        },
      ],
    },
  } as never);
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalUsageCard tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
  const requests = await screen.findByTestId("external-requests");
  expect(within(requests).getByText(/标准费用 0\.2 美元 · 实际扣除 0\.3 美元/)).toBeInTheDocument();
  expect(within(requests).getByText("缓存读 / 写 50 / 5")).toBeInTheDocument();
  expect(within(requests).getByText("账户 b049cab6ae86bf1b")).toBeInTheDocument();
  expect(within(requests).getByText(/2,500 毫秒/)).toBeInTheDocument();
  expect(usage).toHaveBeenCalledOnce();
});

it("reports a failed request detail read without hiding the usage", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(
    caps(["usage.read", "usage.reconcile"]) as never,
  );
  vi.spyOn(api.modelGateway, "getProviderExternalUsage").mockResolvedValue({
    ...USAGE,
    requests_error_class: "backend_precondition",
  } as never);
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalUsageCard tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
  const usage = await screen.findByTestId("external-usage");
  expect(within(usage).getByText(/请求明细读取失败：后端的前置条件未满足/)).toBeInTheDocument();
  expect(within(usage).getByText(/标准费用 0\.75 美元/)).toBeInTheDocument();
});

it("formats LiteLLM usd_per_million_tokens pricing with USD per 1M input unit", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(
    caps(["pricing.read"]) as never,
  );
  vi.spyOn(api.modelGateway, "getProviderExternalPricing").mockResolvedValue({
    ok: true,
    checked_at: NOW,
    pricing: {
      ...META,
      billing_scope: "usd_per_million_tokens",
      multipliers: [],
      models: [
        {
          model: "claude-sonnet-4-5",
          billing_mode: "ratio",
          model_ratio: "3",
          completion_ratio: "5",
        },
      ],
    },
  } as never);
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalUsageCard tenant="acme" provider={{ ...PROVIDER, plugin_key: "litellm" }} />
    </QueryClientProvider>,
  );
  const pricing = await screen.findByTestId("external-pricing");
  expect(within(pricing).getByText(/\$3 \/ 1M 输入 Token/)).toBeInTheDocument();
  expect(within(pricing).getByText(/补全倍率 5/)).toBeInTheDocument();
});
