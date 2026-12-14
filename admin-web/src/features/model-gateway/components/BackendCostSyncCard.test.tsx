import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider, ProviderCapabilities } from "~/features/model-gateway/api";
import { BackendCostSyncCard } from "~/features/model-gateway/components/BackendCostSyncCard";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-25T08:00:00Z"));
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const PROVIDER = {
  id: "mgw_s2a",
  plugin_key: "sub2api",
  provider_kind: "external_connector",
  name: "sub2api",
} as GatewayProvider;

const caps = (supported: boolean): ProviderCapabilities =>
  ({
    provider_id: PROVIDER.id,
    plugin_key: "sub2api",
    plugin_version: "1.2.2",
    available_tiers: supported ? ["inference", "dedicated"] : ["inference"],
    items: [
      supported
        ? { capability: "usage.reconcile", tier: "dedicated", status: "supported" }
        : {
            capability: "usage.reconcile",
            tier: "dedicated",
            status: "unsupported",
            reason: "tier_unavailable",
          },
    ],
  }) as ProviderCapabilities;

function setup(recording: boolean, supported = true) {
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_1",
    slug: "acme",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      record_backend_cost: recording,
    },
  } as never);
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(supported) as never);
  const sync = vi.spyOn(api.modelGateway, "syncProviderBackendCosts").mockResolvedValue({
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    from: "2026-10-25",
    to: "2026-10-25",
    unit: "usd",
    backend_records: 5,
    recorded: 4,
    unmatched: 1,
    backend_truncated: false,
  } as never);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <BackendCostSyncCard tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
  return sync;
}

it("is off by default and does not offer a sync (item 202)", async () => {
  const sync = setup(false);
  expect(await screen.findByTestId("backend-cost-sync-off")).toBeVisible();
  expect(screen.queryByRole("button", { name: "同步后端费用" })).toBeNull();
  expect(sync).not.toHaveBeenCalled();
});

it("explains when the connection cannot reconcile", async () => {
  setup(true, false);
  expect(await screen.findByTestId("backend-cost-sync-unavailable")).toBeVisible();
});

it("syncs the chosen range and shows the counts", async () => {
  const user = userEvent.setup();
  const sync = setup(true);
  await user.click(await screen.findByRole("button", { name: "同步后端费用" }));
  await waitFor(() =>
    expect(sync).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: "mgw_s2a" },
      body: { from: "2026-10-25", to: "2026-10-25" },
    }),
  );
  expect(await screen.findByTestId("backend-cost-sync-result")).toHaveTextContent(
    "已记录 4 条后端费用（单位：美元）",
  );
});
