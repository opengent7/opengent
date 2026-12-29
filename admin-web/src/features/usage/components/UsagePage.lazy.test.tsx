import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import {
  clearLazyChunkCacheForTest,
  setLazyChunkInterceptorForTest,
} from "~/components/LazyChunkBoundary";
import type { TenantAccess } from "~/features/access/permissions";
import { LlmOverviewSection } from "~/features/usage/components/LlmOverviewSection";
import { UsagePage } from "~/features/usage/components/UsagePage";
import { usageSearch } from "~/features/usage/search";

type Overview = components["schemas"]["LlmUsageOverview"];

const access: TenantAccess = {
  tenant: { id: "tnt_1", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const sampleOverview: Overview = {
  from: "2026-01-01",
  to: "2026-01-31",
  tz: "UTC",
  cost_visible: false,
  totals: {
    request_count: 42,
    attempt_count: 45,
    failed_count: 1,
    denied_count: 0,
    aborted_count: 0,
    usage_reported_count: 42,
    input_tokens: 1000,
    output_tokens: 500,
    cache_read_tokens: 0,
    cache_write_tokens: 0,
    avg_latency_ms: 120,
  },
  daily: [],
  hourly: [],
};

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  setLazyChunkInterceptorForTest(null);
  clearLazyChunkCacheForTest();
  vi.restoreAllMocks();
});

describe("Usage lazy chunk failure recovery", () => {
  it("keeps UsagePage header and tabs interactive when LlmUsagePage chunk fails and recovers on Retry", async () => {
    let attempt = 0;
    setLazyChunkInterceptorForTest(() => {
      attempt += 1;
      if (attempt === 1) {
        return Promise.reject(new TypeError("Failed to fetch LlmUsagePage chunk"));
      }
      return Promise.resolve({
        default: () => <div data-testid="llm-usage-loaded">LLM Usage Ready</div>,
      } as never);
    });

    const user = userEvent.setup();
    const onSearch = vi.fn();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <UsagePage
          access={access}
          search={usageSearch.parse({ view: "llm" })}
          onSearch={onSearch}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByRole("alert")).toBeVisible();
    const tabs = screen.getAllByRole("tab");
    expect(tabs.length).toBeGreaterThanOrEqual(2);

    await user.click(tabs[0]!);
    expect(onSearch).toHaveBeenCalledWith(expect.objectContaining({ view: "resources" }));

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByTestId("llm-usage-loaded")).toBeVisible();
    expect(attempt).toBe(2);
  });

  it("keeps LlmOverviewSection KPI cards visible when chart chunk fails and recovers on Retry", async () => {
    let attempt = 0;
    setLazyChunkInterceptorForTest(() => {
      attempt += 1;
      if (attempt === 1) {
        return Promise.reject(new TypeError("Failed to fetch LlmTrendChartsGrid chunk"));
      }
      return Promise.resolve({
        default: () => <div data-testid="llm-charts-loaded">Trend Charts Ready</div>,
      } as never);
    });

    const user = userEvent.setup();

    render(
      <LlmOverviewSection
        overview={sampleOverview}
        isPending={false}
        error={null}
        onRetry={vi.fn()}
        effectiveGranularity="day"
        tz="UTC"
        locale="en-US"
      />,
    );

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.getByText("42")).toBeVisible();
    expect(screen.getByText("1,500")).toBeVisible();

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByTestId("llm-charts-loaded")).toBeVisible();
    expect(attempt).toBe(2);
  });
});
