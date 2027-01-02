import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeAll, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { backendCostRange } from "~/features/usage/components/LlmBackendCostsView";
import { UsagePage } from "~/features/usage/components/UsagePage";
import { type UsageSearch, usageSearch } from "~/features/usage/search";

beforeAll(async () => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  await import("~/features/usage/components/LlmUsagePage");
});
afterEach(() => vi.restoreAllMocks());

const tenant = { id: "tnt_1", slug: "acme", name: "Acme", status: "active" as const };
const access = (
  role: "tenant_admin" | "auditor" | "member",
  managed: string[] = [],
): TenantAccess => ({
  tenant,
  isSuperAdmin: false,
  tenantRole: role,
  viaPlatform: false,
  managedProjectIds: managed,
});

const today = new Date().toISOString().slice(0, 10);
const SEARCH: UsageSearch = usageSearch.parse({
  view: "llm",
  llm_view: "backend_costs",
  from: today,
  to: today,
  tz: "UTC",
});

const LIST: components["schemas"]["LlmBackendCostList"] = {
  from: today,
  to: today,
  totals: [
    {
      provider_id: "mgw_1",
      provider_name: "sub2api",
      unit: "usd",
      record_count: 1,
      actual_cost: "0.0155",
      standard_cost: "0.013",
      actual_usd: "0.0155",
      reversed_estimate_usd: "0.0138",
    },
  ],
  items: [
    {
      provider_id: "mgw_1",
      provider_name: "sub2api",
      request_id: "lrq_1",
      attempt_id: "lat_1",
      backend_request_id: "req-backend-1",
      started_at: `${today}T07:30:00Z`,
      unit: "usd",
      currency: "USD",
      actual_cost: "0.0155",
      standard_cost: "0.013",
      actual_usd: "0.0155",
      estimate_reversed: true,
      reversed_estimate_usd: "0.0138",
      synced_at: `${today}T08:00:00Z`,
    },
  ],
};

function setup(who: TenantAccess, recordBackendCost = true, search = SEARCH) {
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_1",
    slug: "acme",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      record_backend_cost: recordBackendCost,
    },
  } as never);
  const list = vi.spyOn(api.llmUsage, "listBackendCosts").mockResolvedValue(LIST as never);
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
    items: [{ id: "mgw_1", name: "sub2api" }],
  } as never);
  const getOverview = vi.spyOn(api.llmUsage, "getOverview").mockResolvedValue({
    from: today,
    to: today,
    tz: "UTC",
    cost_visible: true,
    totals: {
      request_count: 0,
      attempt_count: 0,
      failed_count: 0,
      denied_count: 0,
      aborted_count: 0,
      usage_reported_count: 0,
      input_tokens: 0,
      output_tokens: 0,
      cache_read_tokens: 0,
      cache_write_tokens: 0,
      avg_latency_ms: 0,
    },
    daily: [],
  } as never);
  vi.spyOn(api.llmUsage, "getReport").mockResolvedValue({ items: [], totals: {} } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <UsagePage access={who} search={search} onSearch={vi.fn()} />
    </QueryClientProvider>,
  );
  return { list, getOverview };
}

it.each([
  ["auditor", access("auditor")],
  ["project admin", access("member", ["prj_1"])],
])("hides backend costs from a %s and shows the report instead", async (_name, who) => {
  const { list, getOverview } = setup(who);
  expect(screen.queryByRole("tab", { name: "后端实际费用" })).toBeNull();
  await waitFor(() => expect(getOverview).toHaveBeenCalled());
  expect(list).not.toHaveBeenCalled();
});

it("clips the page range to the 30-day retention of backend costs and flags out-of-range windows", () => {
  const now = new Date("2026-10-25T08:00:00Z");
  expect(backendCostRange("2026-09-01", "2026-10-25", now)).toEqual({
    from: "2026-09-26",
    to: "2026-10-25",
    outOfRange: false,
    oldest: "2026-09-26",
    today: "2026-10-25",
  });
  expect(backendCostRange("2026-10-20", "2026-10-27", now)).toEqual({
    from: "2026-10-20",
    to: "2026-10-25",
    outOfRange: false,
    oldest: "2026-09-26",
    today: "2026-10-25",
  });
  expect(backendCostRange("2026-09-01", "2026-09-10", now)).toEqual({
    from: "",
    to: "",
    outOfRange: true,
    oldest: "2026-09-26",
    today: "2026-10-25",
  });
  expect(backendCostRange("2026-11-01", "2026-11-10", now)).toEqual({
    from: "",
    to: "",
    outOfRange: true,
    oldest: "2026-09-26",
    today: "2026-10-25",
  });
});

it("disables the backend costs query and displays a notice when the selected range is out of retention", async () => {
  const { list } = setup(access("tenant_admin"), true, {
    ...SEARCH,
    from: "2020-01-01",
    to: "2020-01-10",
  });
  expect(await screen.findByTestId("backend-costs-out-of-range")).toBeVisible();
  expect(list).not.toHaveBeenCalled();
});

it("keeps the friendly provider name in the filter trigger when bc_provider is selected", async () => {
  setup(access("tenant_admin"), true, { ...SEARCH, bc_provider: "mgw_1" });
  const filterBtn = await screen.findByRole("combobox", { name: "连接" });
  await waitFor(() => expect(filterBtn).toHaveTextContent("sub2api"));
  expect(filterBtn).not.toHaveTextContent("mgw_1");
});

it("virtualizes 2,000 backend cost totals rows and updates the visible slice on scroll", async () => {
  const hugeTotals = Array.from({ length: 2000 }, (_, i) => ({
    provider_id: `mgw_${String(i).padStart(4, "0")}`,
    provider_name: `Provider ${String(i).padStart(4, "0")}`,
    unit: "usd" as const,
    record_count: i + 1,
    actual_cost: "1.25",
    standard_cost: "1.00",
    actual_usd: "1.25",
    reversed_estimate_usd: "1.00",
  }));
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_1",
    slug: "acme",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      record_backend_cost: true,
    },
  } as never);
  vi.spyOn(api.llmUsage, "listBackendCosts").mockResolvedValue({
    ...LIST,
    totals: hugeTotals,
    items: [],
  } as never);
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] } as never);

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <UsagePage access={access("tenant_admin")} search={SEARCH} onSearch={vi.fn()} />
    </QueryClientProvider>,
  );

  const tables = await screen.findAllByRole("table");
  const totalsTable = tables[0]!;
  expect(totalsTable).toHaveAttribute("aria-rowcount", "2001");
  expect(within(totalsTable).getAllByRole("row").length).toBeLessThan(35);
  expect(within(totalsTable).getByText("Provider 0000")).toBeInTheDocument();
  expect(within(totalsTable).queryByText("Provider 1999")).toBeNull();

  const scroller = totalsTable.closest('[data-slot="table-container"]') as HTMLElement;
  scroller.scrollTop = 1500 * 44;
  fireEvent.scroll(scroller);

  await waitFor(() => expect(within(totalsTable).getByText("Provider 1500")).toBeInTheDocument());
  expect(within(totalsTable).queryByText("Provider 0000")).toBeNull();
});
