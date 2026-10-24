import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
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
