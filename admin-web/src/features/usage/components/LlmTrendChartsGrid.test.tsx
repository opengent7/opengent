import { act, fireEvent, render } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import {
  bucketTrendSeries,
  buildLlmTrendSeries,
  formatCompactCurrencyAxis,
  formatTrendBucketLabel,
  formatTrendBucketShort,
  LlmTrendChartsGrid,
  MAX_CHART_BUCKETS,
  type LlmTrendPoint,
} from "~/features/usage/components/LlmTrendChartsGrid";
import * as formatLib from "~/lib/format";

const ORIG_GET_BCR = Element.prototype.getBoundingClientRect;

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

type ExtendedPoint = LlmTrendPoint & { custom_metric: number };

function makeTrendPoints(count: number): ExtendedPoint[] {
  const startUtc = Date.UTC(2020, 0, 1);
  return Array.from({ length: count }, (_, i) => {
    const iso = new Date(startUtc + i * 86_400_000).toISOString().slice(0, 10);
    const input = 1000 + i * 7;
    const output = 400 + (i % 13) * 11;
    const cacheRead = 800 + (i % 17) * 19;
    const cacheWrite = 150 + (i % 7) * 5;
    const costUsd = ((i % 20) + 1) * 0.25;
    return {
      idx: i,
      date: iso,
      tooltipLabel: iso,
      bucketCount: 1,
      requests: 10 + (i % 29),
      tokens: input + output + cacheRead + cacheWrite,
      input_tokens: input,
      output_tokens: output,
      cache_read_tokens: cacheRead,
      cache_write_tokens: cacheWrite,
      cost: costUsd,
      custom_metric: (i % 5) + 1,
    };
  });
}

function makeDailyApiSeries(count: number, startUtc = Date.UTC(2025, 0, 1)) {
  return Array.from({ length: count }, (_, i) => ({
    date: new Date(startUtc + i * 86_400_000).toISOString().slice(0, 10),
    metrics: {
      request_count: 15 + (i % 20),
      attempt_count: 16 + (i % 20),
      failed_count: i % 3,
      denied_count: 0,
      aborted_count: 0,
      usage_reported_count: 15 + (i % 20),
      input_tokens: 1000 + i * 10,
      output_tokens: 500,
      cache_read_tokens: 200,
      cache_write_tokens: 100,
      avg_latency_ms: 120,
    },
    cost: {
      estimated: [{ currency: "USD" as const, amount: "1.25", request_count: 15 }],
      unpriced_request_count: 0,
    },
  }));
}

function makeHourlyApiSeries(count: number, startUtc = Date.UTC(2026, 9, 6, 0, 0, 0)) {
  return Array.from({ length: count }, (_, i) => ({
    hour: new Date(startUtc + i * 3_600_000).toISOString(),
    metrics: {
      request_count: 5 + (i % 12),
      attempt_count: 5 + (i % 12),
      failed_count: 0,
      denied_count: 0,
      aborted_count: 0,
      usage_reported_count: 5 + (i % 12),
      input_tokens: 400 + i * 3,
      output_tokens: 200,
      cache_read_tokens: 100,
      cache_write_tokens: 50,
      avg_latency_ms: 90,
    },
    cost: {
      estimated: [{ currency: "USD" as const, amount: "0.50", request_count: 5 }],
      unpriced_request_count: 0,
    },
  }));
}

function stubChartRect(width = 480, height = 224) {
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
    if (this.getAttribute("data-slot") === "chart") {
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
}

const NUMERIC_FIELDS = [
  "requests",
  "tokens",
  "input_tokens",
  "output_tokens",
  "cache_read_tokens",
  "cache_write_tokens",
  "cost",
  "custom_metric",
] as const;

describe("bucketTrendSeries", () => {
  it.each([0, 1, 89, 90, 91, 336, 365, 1095, 3650] as const)(
    "preserves exact totals, bounds length, and does not mutate input for %i points",
    (count) => {
      const input = makeTrendPoints(count);
      const snapshot = structuredClone(input);
      Object.freeze(input);
      for (const point of input) Object.freeze(point);

      const output = bucketTrendSeries(input, MAX_CHART_BUCKETS);

      expect(input).toEqual(snapshot);

      if (count === 0) {
        expect(output).toEqual([]);
        return;
      }

      if (count <= MAX_CHART_BUCKETS) {
        expect(output).toBe(input);
        expect(output).toHaveLength(count);
        return;
      }

      expect(output).toHaveLength(MAX_CHART_BUCKETS);
      expect(output.map((p) => p.idx)).toEqual(
        Array.from({ length: MAX_CHART_BUCKETS }, (_, i) => i),
      );
      expect(output.reduce((acc, p) => acc + p.bucketCount, 0)).toBe(count);

      for (const field of NUMERIC_FIELDS) {
        const rawSum = input.reduce((acc, p) => acc + p[field], 0);
        const bucketSum = output.reduce((acc, p) => acc + p[field], 0);
        expect(bucketSum).toBeCloseTo(rawSum, 10);
      }

      expect(output[0]?.date).toBe(input[0]?.date);
      expect(output.at(-1)?.date).toBe(input.at(-1)?.date);
    },
  );

  it("formats single-item buckets without range dash and multi-item buckets as startLabel – endLabel", () => {
    const input = makeTrendPoints(91);
    const output = bucketTrendSeries(input, 90);

    const singleBuckets = output.filter((p) => p.bucketCount === 1);
    const multiBuckets = output.filter((p) => p.bucketCount > 1);
    expect(singleBuckets).toHaveLength(89);
    expect(multiBuckets).toHaveLength(1);

    for (const single of singleBuckets) {
      expect(single.tooltipLabel).not.toContain("–");
      expect(single.tooltipLabel).toBe(single.date);
    }

    const multi = multiBuckets[0]!;
    expect(multi.bucketCount).toBe(2);
    expect(multi.tooltipLabel).toContain(" – ");
    const [startStr, endStr] = multi.tooltipLabel.split(" – ");
    expect(startStr).not.toBe(endStr);

    expect(formatTrendBucketLabel("1/1", "1/1", 2)).toBe("1/1");
    expect(formatTrendBucketLabel("1/1", "1/4", 1)).toBe("1/1");
    expect(formatTrendBucketLabel("1/1", "1/4", 4)).toBe("1/1 – 1/4");
    expect(formatTrendBucketShort("1/1", "1/4", false)).toBe("1/1");
    expect(formatTrendBucketShort("12/28", "12/31", true)).toBe("12/31");
  });

  it("handles NaN, Infinity, zeros, sparse numeric fields, and invalid maxBuckets safely", () => {
    const input = Array.from({ length: 120 }, (_, i) => ({
      idx: i,
      date: `D${i}`,
      tooltipLabel: `D${i}`,
      bucketCount: 1,
      requests:
        i % 10 === 0 ? Number.NaN : i % 15 === 0 ? Number.POSITIVE_INFINITY : i % 4 === 0 ? 0 : 3,
      input_tokens: i % 7 === 0 ? Number.NEGATIVE_INFINITY : 10,
      output_tokens: 0,
      cache_read_tokens: Number.NaN,
      cache_write_tokens: 5,
      cost: i === 0 ? Number.NaN : 0.5,
      tokens: 15,
      sparse_metric: i % 3 === 0 ? 2 : undefined,
    }));

    const out = bucketTrendSeries(input, 20);
    expect(out).toHaveLength(20);
    for (const bucket of out) {
      expect(Number.isFinite(bucket.requests)).toBe(true);
      expect(Number.isFinite(bucket.input_tokens)).toBe(true);
      expect(Number.isFinite(bucket.output_tokens)).toBe(true);
      expect(Number.isFinite(bucket.cache_read_tokens)).toBe(true);
      expect(Number.isFinite(bucket.cache_write_tokens)).toBe(true);
      expect(Number.isFinite(bucket.cost)).toBe(true);
      expect(bucket.output_tokens).toBe(0);
      expect(bucket.cache_read_tokens).toBe(0);
    }

    const expectedRequests = input.reduce(
      (acc, p) => acc + (Number.isFinite(p.requests) ? p.requests : 0),
      0,
    );
    expect(out.reduce((acc, p) => acc + p.requests, 0)).toBe(expectedRequests);
    expect(out.reduce((acc, p) => acc + (p.sparse_metric ?? 0), 0)).toBe(
      input.filter((_, i) => i % 3 === 0).length * 2,
    );

    expect(bucketTrendSeries(input, 0)).toHaveLength(MAX_CHART_BUCKETS);
    expect(bucketTrendSeries(input, -10)).toHaveLength(MAX_CHART_BUCKETS);
    expect(bucketTrendSeries(input, Number.NaN)).toHaveLength(MAX_CHART_BUCKETS);
    expect(bucketTrendSeries(input, Number.POSITIVE_INFINITY)).toHaveLength(MAX_CHART_BUCKETS);
    expect(bucketTrendSeries(input, 1)).toHaveLength(1);
    expect(bucketTrendSeries(input, 1)[0]?.bucketCount).toBe(120);
  });
});

describe("LlmTrendChartsGrid rendering and animation behavior", () => {
  it("caps rendered bar rectangles at 90 per chart for 365-day daily and 336-hour hourly series", () => {
    stubChartRect(480, 224);

    const { container: dailyContainer, unmount: unmountDaily } = render(
      <LlmTrendChartsGrid
        daily={makeDailyApiSeries(365)}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={true}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );
    const dailyCharts = Array.from(dailyContainer.querySelectorAll('[data-slot="chart"]'));
    expect(dailyCharts).toHaveLength(3);
    for (const chart of dailyCharts) {
      expect(chart.querySelectorAll("[data-chart-bar]")).toHaveLength(MAX_CHART_BUCKETS);
    }
    unmountDaily();

    const { container: hourlyContainer, unmount: unmountHourly } = render(
      <LlmTrendChartsGrid
        daily={makeDailyApiSeries(14)}
        hourly={makeHourlyApiSeries(336)}
        effectiveGranularity="hour"
        costVisible={true}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );
    const hourlyCharts = Array.from(hourlyContainer.querySelectorAll('[data-slot="chart"]'));
    expect(hourlyCharts).toHaveLength(3);
    for (const chart of hourlyCharts) {
      expect(chart.querySelectorAll("[data-chart-bar]")).toHaveLength(MAX_CHART_BUCKETS);
    }
    unmountHourly();
  });

  it("preserves exact bar counts for series within MAX_CHART_BUCKETS and renders bars immediately without JS animation", () => {
    stubChartRect(480, 224);
    vi.spyOn(window, "requestAnimationFrame").mockImplementation(() => 1);
    vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }));

    const { container, unmount } = render(
      <LlmTrendChartsGrid
        daily={makeDailyApiSeries(14)}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={false}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );

    const charts = Array.from(container.querySelectorAll('[data-slot="chart"]'));
    expect(charts).toHaveLength(2);
    for (const chart of charts) {
      const bars = Array.from(chart.querySelectorAll("[data-chart-bar]"));
      expect(bars).toHaveLength(14);
      for (const bar of bars) {
        expect(Number(bar.getAttribute("height"))).toBeGreaterThan(0);
      }
    }
    unmount();
  });

  it("shows full bucket range and formatted currency value on hover and keyboard focus", () => {
    stubChartRect(480, 224);
    const { container, unmount } = render(
      <LlmTrendChartsGrid
        daily={makeDailyApiSeries(365)}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={true}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );

    const charts = Array.from(container.querySelectorAll('[data-slot="chart"]'));
    expect(charts).toHaveLength(3);
    const costChart = charts[2]!;
    const svg = costChart.querySelector("svg")!;

    fireEvent.focus(svg);
    const tooltip = costChart.querySelector("[data-chart-tooltip]") as HTMLElement | null;
    expect(tooltip).not.toBeNull();
    expect(tooltip?.textContent).toContain("–");
    expect(tooltip?.textContent).toContain("$");

    fireEvent.keyDown(svg, { key: "End" });
    expect(costChart.querySelector("[data-chart-tooltip]")?.textContent).toContain("12/31");

    fireEvent.blur(svg);
    expect(costChart.querySelector("[data-chart-tooltip]")).toBeNull();
    unmount();
  });

  it("formats compact currency Y-axis ticks for large values while preserving sub-cent precision and exact tooltip amounts", () => {
    expect(formatCompactCurrencyAxis(0, "en-US")).toBe("$0");
    expect(formatCompactCurrencyAxis(0.0004, "en-US")).toBe("$0.0004");
    expect(formatCompactCurrencyAxis(50_000, "en-US")).toBe("$50K");
    expect(formatCompactCurrencyAxis(1_200_000, "en-US")).toBe("$1.2M");
    expect(formatCompactCurrencyAxis(1_000_000_000, "en-US")).toBe("$1B");
    expect(formatCompactCurrencyAxis(0.0004, "zh-CN")).toContain("0.0004");
    expect(formatCompactCurrencyAxis(1_000_000_000, "zh-CN")).toMatch(/亿|B/);

    stubChartRect(310, 224);
    const largeCostSeries = makeDailyApiSeries(3).map((d, i) => ({
      ...d,
      cost: {
        estimated: [
          {
            currency: "USD" as const,
            amount: i === 2 ? "1000000000.00" : "250000000.00",
            request_count: 15,
          },
        ],
        unpriced_request_count: 0,
      },
    }));

    const { container: largeView, unmount: unmountLarge } = render(
      <LlmTrendChartsGrid
        daily={largeCostSeries}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={true}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );
    const largeCostChart = largeView.querySelectorAll('[data-slot="chart"]')[2]!;
    const largeYTicks = Array.from(
      largeCostChart.querySelectorAll('[data-chart-axis="y"] [data-chart-tick]'),
    ).map((el) => el.textContent ?? "");
    expect(largeYTicks.some((t) => t.includes("B") || t.includes("M"))).toBe(true);
    expect(largeYTicks.every((t) => !t.includes("1,000,000,000"))).toBe(true);

    const largeSvg = largeCostChart.querySelector("svg")!;
    fireEvent.focus(largeSvg);
    fireEvent.keyDown(largeSvg, { key: "End" });
    expect(largeCostChart.querySelector("[data-chart-tooltip]")?.textContent).toContain(
      "$1,000,000,000.00",
    );
    unmountLarge();

    const tinyCostSeries = makeDailyApiSeries(2).map((d) => ({
      ...d,
      cost: {
        estimated: [{ currency: "USD" as const, amount: "0.0004", request_count: 1 }],
        unpriced_request_count: 0,
      },
    }));
    const { container: tinyView, unmount: unmountTiny } = render(
      <LlmTrendChartsGrid
        daily={tinyCostSeries}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={true}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );
    const tinyCostChart = tinyView.querySelectorAll('[data-slot="chart"]')[2]!;
    const tinyYTicks = Array.from(
      tinyCostChart.querySelectorAll('[data-chart-axis="y"] [data-chart-tick]'),
    ).map((el) => el.textContent ?? "");
    expect(tinyYTicks.some((t) => t.includes("$0.0004"))).toBe(true);
    unmountTiny();
  });

  it("keeps trend series data stable without rebuilding across containerWidth resize events", () => {
    let observerCallback: ResizeObserverCallback | null = null;
    const origResizeObserver = globalThis.ResizeObserver;
    class ControlledResizeObserver {
      constructor(cb: ResizeObserverCallback) {
        observerCallback = cb;
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal("ResizeObserver", ControlledResizeObserver);
    stubChartRect(640, 224);

    const monthDaySpy = vi.spyOn(formatLib, "formatMonthDay");
    try {
      const daily = makeDailyApiSeries(120);
      const { unmount } = render(
        <LlmTrendChartsGrid
          daily={daily}
          hourly={undefined}
          effectiveGranularity="day"
          costVisible={true}
          isPending={false}
          locale="en-US"
          tz="UTC"
        />,
      );
      expect(monthDaySpy).toHaveBeenCalledTimes(120);

      act(() => {
        observerCallback?.(
          [{ contentRect: { width: 320, height: 224 } } as ResizeObserverEntry],
          {} as ResizeObserver,
        );
      });
      expect(monthDaySpy).toHaveBeenCalledTimes(120);

      unmount();
    } finally {
      vi.stubGlobal("ResizeObserver", origResizeObserver);
    }
  });

  it("buckets 3,650 daily and 8,760 hourly points before formatting labels (at most 180 Intl calls) with exact parity", () => {
    const daily = makeDailyApiSeries(3650);
    const naiveDaily = bucketTrendSeries(
      daily.map((d, idx) => {
        const label = formatLib.formatMonthDay(`${d.date}T00:00:00Z`, "en-US", "UTC");
        const tokens =
          d.metrics.input_tokens +
          d.metrics.output_tokens +
          d.metrics.cache_read_tokens +
          d.metrics.cache_write_tokens;
        return {
          idx,
          date: label,
          tooltipLabel: label,
          bucketCount: 1,
          requests: d.metrics.request_count,
          tokens,
          input_tokens: d.metrics.input_tokens,
          output_tokens: d.metrics.output_tokens,
          cache_read_tokens: d.metrics.cache_read_tokens,
          cache_write_tokens: d.metrics.cache_write_tokens,
          cost: Number(d.cost.estimated[0]!.amount),
        };
      }),
      MAX_CHART_BUCKETS,
    );

    const monthDaySpy = vi.spyOn(formatLib, "formatMonthDay");
    const fastDaily = buildLlmTrendSeries(daily, undefined, false, "en-US", "UTC");
    expect(monthDaySpy).toHaveBeenCalledTimes(180);
    expect(fastDaily).toEqual(naiveDaily);

    const hourly = makeHourlyApiSeries(8760);
    const OrigDTF = Intl.DateTimeFormat;
    const hourFmt = new OrigDTF("en-GB", {
      timeZone: "Asia/Tokyo",
      month: "numeric",
      day: "numeric",
      hour: "2-digit",
      hour12: false,
    });
    const naiveHourly = bucketTrendSeries(
      hourly.map((h, idx) => {
        const label = hourFmt.format(new Date(h.hour));
        const tokens =
          h.metrics.input_tokens +
          h.metrics.output_tokens +
          h.metrics.cache_read_tokens +
          h.metrics.cache_write_tokens;
        return {
          idx,
          date: label,
          tooltipLabel: label,
          bucketCount: 1,
          requests: h.metrics.request_count,
          tokens,
          input_tokens: h.metrics.input_tokens,
          output_tokens: h.metrics.output_tokens,
          cache_read_tokens: h.metrics.cache_read_tokens,
          cache_write_tokens: h.metrics.cache_write_tokens,
          cost: Number(h.cost.estimated[0]!.amount),
        };
      }),
      MAX_CHART_BUCKETS,
    );

    let intlFormatCalls = 0;
    vi.spyOn(Intl, "DateTimeFormat").mockImplementation(function (
      this: unknown,
      ...args: ConstructorParameters<typeof Intl.DateTimeFormat>
    ) {
      const real = new OrigDTF(...args);
      return {
        format: (date?: Date | number) => {
          intlFormatCalls += 1;
          return real.format(date);
        },
      } as unknown as Intl.DateTimeFormat;
    } as unknown as typeof Intl.DateTimeFormat);
    const fastHourly = buildLlmTrendSeries(undefined, hourly, true, "en-GB", "Asia/Tokyo");
    expect(intlFormatCalls).toBe(180);
    expect(fastHourly).toEqual(naiveHourly);
  });
});
