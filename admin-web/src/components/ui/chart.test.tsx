import { render } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import {
  computeAxisTickInterval,
  computeMaxAxisTicks,
  sampleAxisTickIndices,
} from "~/components/ui/chart";
import {
  DashboardCapacityChart,
  DashboardTrendChart,
} from "~/features/dashboard/components/DashboardCharts";
import { LlmTrendChartsGrid } from "~/features/usage/components/LlmTrendChartsGrid";

const RECHARTS_DOM_UTILS_MODULE = "recharts/es6/util/DOMUtils";
const ORIG_GET_BCR = Element.prototype.getBoundingClientRect;
let clearStringCache: () => void = () => {};

beforeAll(async () => {
  const domUtils = (await import(RECHARTS_DOM_UTILS_MODULE)) as {
    clearStringCache: () => void;
  };
  clearStringCache = domUtils.clearStringCache;
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  vi.restoreAllMocks();
  clearStringCache();
});

function makeContinuousDates(count: number, startUtc = Date.UTC(2024, 0, 1)): string[] {
  return Array.from({ length: count }, (_, i) =>
    new Date(startUtc + i * 86_400_000).toISOString().slice(0, 10),
  );
}

function makeDailySeries(count: number, startUtc = Date.UTC(2024, 0, 1)) {
  return makeContinuousDates(count, startUtc).map((date, i) => ({
    date,
    metrics: {
      request_count: 10 + i,
      attempt_count: 10 + i,
      failed_count: 0,
      denied_count: 0,
      aborted_count: 0,
      usage_reported_count: 10 + i,
      input_tokens: 1000 + i,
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
}

function makeHourlySeries(count: number) {
  const base = Date.UTC(2026, 9, 15, 0, 0, 0);
  return Array.from({ length: count }, (_, i) => ({
    hour: new Date(base + i * 3_600_000).toISOString(),
    metrics: {
      request_count: 10 + i,
      attempt_count: 10 + i,
      failed_count: 0,
      denied_count: 0,
      aborted_count: 0,
      usage_reported_count: 10 + i,
      input_tokens: 1000 + i,
      output_tokens: 500,
      cache_read_tokens: 200,
      cache_write_tokens: 100,
      avg_latency_ms: 100,
    },
    cost: {
      estimated: [{ currency: "USD" as const, amount: "0.75", request_count: 10 }],
      unpriced_request_count: 0,
    },
  }));
}

function stubChartRect(width: number, height = 224) {
  let spanMeasures = 0;
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
    if (this.id === "recharts_measurement_span") {
      spanMeasures += 1;
    }
    if (
      this.getAttribute("data-slot") === "chart" ||
      this.classList.contains("recharts-responsive-container")
    ) {
      return {
        width,
        height,
        top: 0,
        left: 0,
        right: width,
        bottom: height,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      } as DOMRect;
    }
    return ORIG_GET_BCR.call(this);
  });
  return {
    getSpanMeasures: () => spanMeasures,
    resetSpanMeasures: () => {
      spanMeasures = 0;
    },
  };
}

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

describe("computeMaxAxisTicks & sampleAxisTickIndices", () => {
  it.each([
    [220, 66, 84, 5, 1],
    [260, 66, 84, 5, 2],
    [360, 66, 84, 5, 3],
    [640, 66, 84, 5, 5],
    [220, 66, 58, 7, 2],
    [260, 66, 58, 7, 2],
    [360, 66, 58, 7, 3],
    [640, 42, 58, 8, 7],
    [1080, 42, 58, 8, 8],
    [0, 66, 58, 7, 1],
    [Number.NaN, 66, 58, 7, 1],
  ] as const)(
    "bounds max ticks for width=%i reserved=%i label=%i cap=%i -> %i without label overlap",
    (width, reserved, labelWidth, cap, expected) => {
      const k = computeMaxAxisTicks(width, reserved, labelWidth, cap);
      expect(k).toBe(expected);
      if (k >= 2) {
        const plotWidth = width - reserved;
        expect(plotWidth).toBeGreaterThanOrEqual(2 * labelWidth + 12);
      }
      if (k >= 3) {
        const plotWidth = width - reserved;
        expect(plotWidth / (k - 1)).toBeGreaterThanOrEqual(1.5 * labelWidth + 12);
      }
    },
  );

  it.each([
    [0, 7, []],
    [1, 7, [0]],
    [2, 7, [0, 1]],
    [7, 7, [0, 1, 2, 3, 4, 5, 6]],
    [7, 2, [0, 6]],
    [24, 1, [0]],
    [24, 2, [0, 23]],
    [366, 7, [0, 61, 122, 183, 243, 304, 365]],
    [1000, 8, [0, 143, 285, 428, 571, 714, 856, 999]],
  ] as const)(
    "samples start and end indices for count=%i maxTicks=%i",
    (count, maxTicks, expected) => {
      const indices = sampleAxisTickIndices(count, maxTicks);
      expect(indices).toEqual([...expected]);
      if (count >= 2 && maxTicks >= 2) {
        expect(indices[0]).toBe(0);
        expect(indices.at(-1)).toBe(count - 1);
      }
    },
  );
});

describe("Recharts width-aware ticks, reduced motion, and O(1) measurement guard", () => {
  it("renders range start and end dates on 366-day series and adapts hourly ticks for narrow 260px containers", () => {
    stubChartRect(640, 224);
    const daily366 = makeDailySeries(366);
    const { container: wideLlm, unmount: unmountWide } = render(
      <LlmTrendChartsGrid
        daily={daily366}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={false}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );
    const wideLabels = Array.from(
      wideLlm
        .querySelector('[data-slot="chart"]')!
        .querySelectorAll(".recharts-xAxis-tick-labels .recharts-cartesian-axis-tick-value"),
    ).map((el) => el.textContent);
    expect(wideLabels.length).toBeLessThanOrEqual(7);
    expect(wideLabels.length).toBeGreaterThanOrEqual(2);
    expect(wideLabels[0]).toBe("1/1");
    expect(wideLabels.at(-1)).toBe("12/31");
    unmountWide();

    const duplicateEndDaily = makeDailySeries(366, Date.UTC(2025, 0, 1));
    const { container: dupLlm, unmount: unmountDup } = render(
      <LlmTrendChartsGrid
        daily={duplicateEndDaily}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={false}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );
    const dupNodes = Array.from(
      dupLlm
        .querySelector('[data-slot="chart"]')!
        .querySelectorAll(".recharts-xAxis-tick-labels .recharts-cartesian-axis-tick-value"),
    );
    expect(dupNodes.length).toBeGreaterThanOrEqual(2);
    expect(dupNodes[0]?.textContent).toBe("1/1");
    expect(dupNodes.at(-1)?.textContent).toBe("1/1");
    expect(Number(dupNodes.at(-1)?.getAttribute("x"))).toBeGreaterThan(
      Number(dupNodes[0]?.getAttribute("x")),
    );
    unmountDup();

    stubChartRect(260, 224);
    const hourly24 = makeHourlySeries(24);
    const { container: narrowLlm, unmount: unmountNarrow } = render(
      <LlmTrendChartsGrid
        daily={undefined}
        hourly={hourly24}
        effectiveGranularity="hour"
        costVisible={false}
        isPending={false}
        locale="zh-CN"
        tz="UTC"
      />,
    );
    const narrowLabels = Array.from(
      narrowLlm
        .querySelector('[data-slot="chart"]')!
        .querySelectorAll(".recharts-xAxis-tick-labels .recharts-cartesian-axis-tick-value"),
    );
    expect(narrowLabels).toHaveLength(2);
    expect(narrowLabels[0]).toHaveAttribute("text-anchor", "start");
    expect(narrowLabels[1]).toHaveAttribute("text-anchor", "end");
    unmountNarrow();
  });

  it("respects prefers-reduced-motion via Recharts auto animation mode on small series", () => {
    stubChartRect(640, 224);
    const matchMediaSpy = vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
      matches: query.includes("prefers-reduced-motion"),
      media: query,
      onchange: null,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }));

    const smallTrend = makeContinuousDates(7).map((day, i) => ({ day, hours: i + 1 }));
    const { unmount: unmountTrend } = render(
      <DashboardTrendChart
        data={smallTrend}
        config={{ hours: { label: "Hours", color: "var(--chart-1)" } }}
        ariaLabel="Trend"
        maxBarSize={40}
      />,
    );
    const { unmount: unmountLlm } = render(
      <LlmTrendChartsGrid
        daily={makeDailySeries(7)}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={false}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );

    expect(
      matchMediaSpy.mock.calls.some(([query]) => String(query).includes("prefers-reduced-motion")),
    ).toBe(true);
    unmountTrend();
    unmountLlm();
  });

  it("keeps recharts_measurement_span measurements O(1) across isolated 366-point and 1,000-point chart sets", () => {
    const tracker = stubChartRect(640, 224);

    const renderFullSet = (count: number) => {
      const dates = makeContinuousDates(count);
      const trendData = dates.map((day, i) => ({ day, hours: (i % 12) + 1 }));
      const capacityData = Array.from({ length: count }, (_, i) => ({
        name: `node-${i + 1}`,
        cpu: (i * 5) % 100,
        memory: (i * 7) % 100,
      }));
      const dailyData = makeDailySeries(count);

      const t = render(
        <DashboardTrendChart
          data={trendData}
          config={{ hours: { label: "Hours", color: "var(--chart-1)" } }}
          ariaLabel="Trend"
          maxBarSize={18}
        />,
      );
      const c = render(
        <DashboardCapacityChart
          data={capacityData}
          config={{
            cpu: { label: "CPU", color: "var(--chart-1)" },
            memory: { label: "Memory", color: "var(--chart-2)" },
          }}
          ariaLabel="Capacity"
        />,
      );
      const l = render(
        <LlmTrendChartsGrid
          daily={dailyData}
          hourly={undefined}
          effectiveGranularity="day"
          costVisible={true}
          isPending={false}
          locale="en-US"
          tz="UTC"
        />,
      );
      return () => {
        t.unmount();
        c.unmount();
        l.unmount();
      };
    };

    clearStringCache();
    tracker.resetSpanMeasures();
    const unmount366 = renderFullSet(366);
    const measuresAt366 = tracker.getSpanMeasures();
    unmount366();

    clearStringCache();
    tracker.resetSpanMeasures();
    const unmount1000 = renderFullSet(1000);
    const measuresAt1000 = tracker.getSpanMeasures();
    unmount1000();

    expect(measuresAt366).toBeLessThan(80);
    expect(measuresAt1000).toBeLessThan(80);
    expect(Math.abs(measuresAt1000 - measuresAt366)).toBeLessThanOrEqual(10);
  });
});
