import { render } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { computeAxisTickInterval } from "~/components/ui/chart";
import {
  DashboardCapacityChart,
  DashboardTrendChart,
} from "~/features/dashboard/components/DashboardCharts";
import { LlmTrendChartsGrid } from "~/features/usage/components/LlmTrendChartsGrid";

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("computeAxisTickInterval", () => {
  it.each([
    [0, undefined, 0],
    [1, undefined, 0],
    [7, undefined, 0],
    [8, undefined, 0],
    [9, undefined, 1],
    [30, undefined, 3],
    [366, undefined, 45],
    [1000, undefined, 124],
    [10000, undefined, 1249],
    [30, 6, 4],
    [366, 7, 52],
    [24, 5, 4],
  ] as const)("computes interval for count=%i maxTicks=%s -> %i", (count, maxTicks, expected) => {
    const interval = computeAxisTickInterval(count, maxTicks);
    expect(interval).toBe(expected);
    if (count > 0) {
      const limit = maxTicks ?? 8;
      const renderedTicks = Math.ceil(count / (interval + 1));
      expect(renderedTicks).toBeLessThanOrEqual(limit);
      expect(renderedTicks).toBeGreaterThanOrEqual(1);
    }
  });

  it("handles negative, NaN, Infinity, and non-positive maxTicks safely", () => {
    expect(computeAxisTickInterval(-10)).toBe(0);
    expect(computeAxisTickInterval(Number.NaN)).toBe(0);
    expect(computeAxisTickInterval(Number.POSITIVE_INFINITY)).toBe(0);
    expect(computeAxisTickInterval(100, 0)).toBe(99);
    expect(computeAxisTickInterval(100, -5)).toBe(99);
    expect(computeAxisTickInterval(100, Number.NaN)).toBe(12);
  });
});

describe("Recharts forced synchronous layout guard", () => {
  it("renders charts at non-zero dimensions with bounded ticks and zero recharts_measurement_span measurements", () => {
    let spanMeasures = 0;
    const origGetBCR = Element.prototype.getBoundingClientRect;
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element,
    ) {
      if (this.id === "recharts_measurement_span") {
        spanMeasures += 1;
      }
      if (this.classList.contains("recharts-responsive-container")) {
        return {
          width: 640,
          height: 224,
          top: 0,
          left: 0,
          right: 640,
          bottom: 224,
          x: 0,
          y: 0,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return origGetBCR.call(this);
    });

    const trend366 = Array.from({ length: 366 }, (_, i) => ({
      day: `Day ${i + 1}`,
      hours: (i % 12) + 1,
    }));
    const capacity20 = Array.from({ length: 20 }, (_, i) => ({
      name: `node-${i + 1}`,
      cpu: (i * 5) % 100,
      memory: (i * 7) % 100,
    }));
    const daily366 = Array.from({ length: 366 }, (_, i) => ({
      date: `2026-01-${String((i % 28) + 1).padStart(2, "0")}`,
      metrics: {
        request_count: 10 + i,
        attempt_count: 10 + i,
        failed_count: 0,
        denied_count: 0,
        aborted_count: 0,
        usage_reported_count: 10 + i,
        input_tokens: 1000,
        output_tokens: 500,
        cache_read_tokens: 200,
        cache_write_tokens: 100,
        avg_latency_ms: 100,
      },
      cost: {
        estimated: [{ currency: "USD" as const, amount: "1.25", request_count: 10 }],
        unpriced_request_count: 0,
      },
    }));

    const { container: trendEl, unmount: unmountTrend } = render(
      <DashboardTrendChart
        data={trend366}
        config={{ hours: { label: "Hours", color: "var(--chart-1)" } }}
        ariaLabel="Trend"
        maxBarSize={18}
      />,
    );
    const { container: capEl, unmount: unmountCap } = render(
      <DashboardCapacityChart
        data={capacity20}
        config={{
          cpu: { label: "CPU", color: "var(--chart-1)" },
          memory: { label: "Memory", color: "var(--chart-2)" },
        }}
        ariaLabel="Capacity"
      />,
    );
    const { container: llmEl, unmount: unmountLlm } = render(
      <LlmTrendChartsGrid
        daily={daily366}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={true}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );

    expect(trendEl.querySelectorAll(".recharts-xAxis .recharts-cartesian-axis-tick").length).toBe(
      8,
    );
    expect(capEl.querySelectorAll(".recharts-yAxis .recharts-cartesian-axis-tick").length).toBe(5);
    expect(
      llmEl
        .querySelector('[data-slot="chart"]')!
        .querySelectorAll(".recharts-xAxis .recharts-cartesian-axis-tick").length,
    ).toBe(7);
    const measuresAt366 = spanMeasures;
    unmountTrend();
    unmountCap();
    unmountLlm();

    spanMeasures = 0;
    const trend1000 = Array.from({ length: 1000 }, (_, i) => ({
      day: `Day ${i + 1}`,
      hours: (i % 12) + 1,
    }));
    const daily1000 = Array.from({ length: 1000 }, (_, i) => ({
      ...daily366[i % daily366.length]!,
      date: `2026-01-${String((i % 28) + 1).padStart(2, "0")}`,
    }));
    const { unmount: unmountTrend1k } = render(
      <DashboardTrendChart
        data={trend1000}
        config={{ hours: { label: "Hours", color: "var(--chart-1)" } }}
        ariaLabel="Trend"
        maxBarSize={18}
      />,
    );
    const { unmount: unmountLlm1k } = render(
      <LlmTrendChartsGrid
        daily={daily1000}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={true}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );
    expect(measuresAt366).toBeLessThan(150);
    expect(spanMeasures).toBeLessThanOrEqual(measuresAt366);
    unmountTrend1k();
    unmountLlm1k();
  });
});
