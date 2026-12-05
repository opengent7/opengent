import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider, ProviderCapabilities } from "~/features/model-gateway/api";
import { ExternalAccountsCard } from "~/features/model-gateway/components/ExternalAccountsCard";

afterEach(() => vi.restoreAllMocks());

const PROVIDER: GatewayProvider = {
  id: "mgw_cpa",
  plugin_key: "cliproxyapi",
  conversion: "opengent",
  provider_kind: "external_connector",
  plugin_version: "1.2.0",
  name: "cpa-dedicated",
  upstream_provider: "",
  upstream_base_url: "",
  backend_version: "",
  inference_base_url: "https://cpa.example.com",
  inference_key_last4: "abcd",
  management_base_url: "https://cpa.example.com",
  management_key_last4: "mgmt",
  external_scope_ref: "",
  management_scope: "dedicated",
  management_identity: "",
  management_result: "ok",
  status: "active",
  allowed_project_ids: [],
  model_sync: "off",
  fetch_models: true,
  auto_disable_missing: false,
  disable_on_empty_list: false,
  notify_email: false,
  created_at: "2026-10-25T08:00:00Z",
  updated_at: "2026-10-25T08:00:00Z",
};

function caps(supported: boolean): ProviderCapabilities {
  return {
    provider_id: PROVIDER.id,
    plugin_key: "cliproxyapi",
    plugin_version: "1.2.0",
    available_tiers: supported ? ["inference", "self", "dedicated"] : ["inference"],
    items: [
      supported
        ? { capability: "accounts.read", tier: "dedicated", status: "supported" }
        : {
            capability: "accounts.read",
            tier: "dedicated",
            status: "unsupported",
            reason: "tier_unavailable",
          },
    ],
  };
}

function renderCard() {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalAccountsCard tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
}

it("lists only the masked label, provider and status of each backend account", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  const read = vi.spyOn(api.modelGateway, "getProviderExternalAccounts").mockResolvedValue({
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    accounts: {
      source: "backend_reported",
      observed_at: "2026-10-25T08:00:00Z",
      backend_version: "v8.0.36",
      warnings: ["version_mismatch"],
      truncated: true,
      accounts: [
        {
          id: "3f2a9c0d1e4b5a67",
          label: "d***@e***.com",
          provider: "codex",
          type: "oauth",
          status: "active",
          success_requests: 7,
          failed_requests: 2,
          next_retry_after: "2026-10-25T09:00:00Z",
        },
        { id: "9b1c7d2e3f4a5b60", label: "cl***ey", provider: "claude", status: "rate_limited" },
      ],
    },
  } as never);
  renderCard();
  const table = await screen.findByRole("table", { name: "外部账号（后端上报）" });
  const rows = within(table).getAllByRole("row");
  expect(rows).toHaveLength(3);
  expect(within(rows[1]!).getByText("d***@e***.com")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("codex")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("可用")).toBeInTheDocument();
  expect(within(rows[2]!).getByText("被限流")).toBeInTheDocument();
  // only the three columns: no IDs, types or request counts
  const text = table.textContent ?? "";
  for (const hidden of ["3f2a9c0d1e4b5a67", "oauth", "7", "09:00"]) {
    expect(text).not.toContain(hidden);
  }
  expect(screen.getByText(/只显示前 500 个/)).toBeInTheDocument();
  expect(screen.getByText(/后端版本 v8\.0\.36/)).toBeInTheDocument();
  expect(screen.getByText(/后端版本与锁定版本不同/)).toBeInTheDocument();
  expect(read).toHaveBeenCalledWith({ path: { provider: "mgw_cpa" } });
});

it("shows the empty state and a failed read's class", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "getProviderExternalAccounts").mockResolvedValue({
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    accounts: { source: "backend_reported", observed_at: "2026-10-25T08:00:00Z", accounts: [] },
  } as never);
  renderCard();
  expect(await screen.findByText("后端没有上游账户")).toBeInTheDocument();
});

it("shows the class of a failed read", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "getProviderExternalAccounts").mockResolvedValue({
    ok: false,
    error_class: "isolation_required",
    checked_at: "2026-10-25T08:00:00Z",
  } as never);
  renderCard();
  expect(await screen.findByText("需要单用户或专属后端的隔离条件")).toBeInTheDocument();
});

it("explains why the accounts cannot be read and does not call the backend", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(false) as never);
  const read = vi.spyOn(api.modelGateway, "getProviderExternalAccounts");
  renderCard();
  expect(await screen.findByTestId("external-accounts-unavailable")).toHaveTextContent(
    "连接不具备需要的管理级别",
  );
  expect(read).not.toHaveBeenCalled();
  expect(screen.queryByRole("button", { name: "重新读取" })).not.toBeInTheDocument();
});

it("shows a loading skeleton, then a request error", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "getProviderExternalAccounts").mockRejectedValue(new Error("boom"));
  renderCard();
  expect(screen.getByTestId("external-accounts-loading")).toBeInTheDocument();
  expect(await screen.findByRole("alert")).toBeInTheDocument();
});
